package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"
	"unicode"

	"charm.land/huh/v2"
	"charm.land/huh/v2/spinner"
	"charm.land/lipgloss/v2"

	"github.com/mathiassol/cloudify/internal/auth"
	"github.com/mathiassol/cloudify/internal/cloudflare"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/daemon"
	"github.com/mathiassol/cloudify/internal/edge"
	"github.com/mathiassol/cloudify/internal/fsutil"
	"github.com/mathiassol/cloudify/internal/hardware"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/version"
)

// ---- look & feel ----

var (
	cAccent = lipgloss.Color("105") // soft indigo, Cloudify's accent
	cOK     = lipgloss.Color("78")
	cWarn   = lipgloss.Color("179")
	cErr    = lipgloss.Color("203")
	cMuted  = lipgloss.Color("245")

	sTitle = lipgloss.NewStyle().Bold(true)
	sMuted = lipgloss.NewStyle().Foreground(cMuted)
	sAcc   = lipgloss.NewStyle().Foreground(cAccent)
	sBox   = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(cAccent).Padding(1, 3)
	sPanel = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("240")).Padding(0, 2)
)

func okLine(s string) string {
	return "  " + lipgloss.NewStyle().Foreground(cOK).Render("✓") + " " + s
}
func warnLine(s string) string {
	return "  " + lipgloss.NewStyle().Foreground(cWarn).Render("!") + " " + s
}
func errLine(s string) string {
	return "  " + lipgloss.NewStyle().Foreground(cErr).Render("✗") + " " + s
}

// cloudifyTheme is huh's Charm theme in Cloudify's colours.
func cloudifyTheme() huh.Theme {
	return huh.ThemeFunc(func(isDark bool) *huh.Styles {
		t := huh.ThemeCharm(isDark)
		acc := cAccent
		t.Focused.Title = t.Focused.Title.Foreground(acc).Bold(true)
		t.Focused.NoteTitle = t.Focused.NoteTitle.Foreground(acc).Bold(true)
		t.Focused.SelectSelector = t.Focused.SelectSelector.Foreground(acc)
		t.Focused.NextIndicator = t.Focused.NextIndicator.Foreground(acc)
		t.Focused.PrevIndicator = t.Focused.PrevIndicator.Foreground(acc)
		t.Focused.MultiSelectSelector = t.Focused.MultiSelectSelector.Foreground(acc)
		t.Focused.SelectedOption = t.Focused.SelectedOption.Foreground(cOK)
		t.Focused.FocusedButton = t.Focused.FocusedButton.Foreground(lipgloss.Color("231")).Background(acc).Bold(true)
		t.Focused.Next = t.Focused.FocusedButton
		t.Focused.TextInput.Prompt = t.Focused.TextInput.Prompt.Foreground(acc)
		t.Focused.TextInput.Cursor = t.Focused.TextInput.Cursor.Foreground(acc)
		t.Focused.Base = t.Focused.Base.BorderForeground(acc)
		t.Blurred = t.Focused
		t.Blurred.Base = t.Focused.Base.BorderStyle(lipgloss.HiddenBorder())
		t.Blurred.NextIndicator = lipgloss.NewStyle()
		t.Blurred.PrevIndicator = lipgloss.NewStyle()
		t.Group.Title = t.Focused.Title
		return t
	})
}

func form(groups ...*huh.Group) *huh.Form {
	return huh.NewForm(groups...).WithTheme(cloudifyTheme())
}

// task runs fn behind a spinner and prints the result line.
func task(title string, fn func() error) error {
	var err error
	_ = spinner.New().Title(" " + title + "…").Action(func() { err = fn() }).Run()
	if err != nil {
		fmt.Println(errLine(title))
		return err
	}
	fmt.Println(okLine(title))
	return nil
}

// ---- wizard ----

type wizard struct {
	ctx     context.Context
	cfgPath string
	dataDir string
	start   bool

	hw     hardware.Info
	mode   string // cloudflare | lan
	token  string
	cf     *cloudflare.Client
	zones  []cloudflare.Zone
	zone   string
	sub    string
	host   string
	user   string
	pass   string
	lanURL string
}

const (
	modeCloudflare = "cloudflare"
	modeLAN        = "lan"
)

var errQuit = errors.New("quit")

func runSetup(ctx context.Context, cfgPath, dataDir string, start bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	w := &wizard{ctx: ctx, cfgPath: cfgPath, dataDir: dataDir, start: start, sub: "console"}
	err := w.run()
	if errors.Is(err, huh.ErrUserAborted) || errors.Is(err, errQuit) {
		fmt.Println()
		fmt.Println(sMuted.Render("  Setup cancelled — nothing was configured. Start again any time with:"))
		fmt.Println("  " + sTitle.Render("sudo cloudifyd setup"))
		fmt.Println()
		os.Exit(130)
	}
	if err != nil {
		fmt.Println()
		fmt.Println(errLine("Setup failed: " + err.Error()))
		fmt.Println(sMuted.Render("    Fix the problem above and run `sudo cloudifyd setup` again — it is safe to re-run."))
		fmt.Println()
		os.Exit(1)
	}
	return nil
}

func (w *wizard) run() error {
	if _, err := os.Stat(w.cfgPath); err == nil {
		return fmt.Errorf("this server is already set up (%s exists). Open the console, or remove that file to start over", w.cfgPath)
	}
	fmt.Println()
	fmt.Println(sBox.Render(sTitle.Render("Cloudify setup") + "  " + sMuted.Render(version.Version) + "\n\n" +
		"A few questions, then your console is live.\n" + sMuted.Render("Takes about two minutes. Press Ctrl+C to cancel at any time.")))
	fmt.Println()

	_ = spinner.New().Title(" Looking at this server…").Action(func() { w.hw = hardware.Detect(w.ctx) }).Run()
	w.printHardware()

	if err := w.askMode(); err != nil {
		return err
	}
	if w.mode == modeCloudflare {
		if err := w.askToken(); err != nil {
			return err
		}
	}
	if w.mode == modeCloudflare {
		if err := w.askDomain(); err != nil {
			return err
		}
	}
	if err := w.askOwner(); err != nil {
		return err
	}
	if err := w.review(); err != nil {
		return err
	}
	return w.apply()
}

func yesNo(b bool, yes, no string) string {
	if b {
		return lipgloss.NewStyle().Foreground(cOK).Render("✓ ") + yes
	}
	return sMuted.Render("– " + no)
}

func (w *wizard) printHardware() {
	h := w.hw
	disk := ""
	for _, d := range h.Disks {
		if d.Mount == "/" || strings.HasPrefix("/var/lib", d.Mount) {
			disk = fmt.Sprintf(" · %.0f GB free", d.FreeGB)
		}
	}
	body := sTitle.Render(h.Hostname) + "  " + sMuted.Render(h.OS) + "\n" +
		fmt.Sprintf("%s · %d cores / %d threads · %.1f GB RAM%s\n", h.CPU.Model, h.CPU.Cores, h.CPU.Threads, float64(h.MemoryMB)/1024, disk) +
		yesNo(h.Runtimes.Container, "containers", "containers (containerd missing — re-run the installer)") + "   " +
		yesNo(h.Runtimes.Sandbox, "gVisor sandboxes", "gVisor sandboxes") + "   " +
		yesNo(h.Runtimes.VM, "KVM virtual machines", "KVM VMs (no hardware virtualization)")
	fmt.Println(sPanel.Render(body))
	fmt.Println()
}

func (w *wizard) askMode() error {
	w.mode = modeCloudflare
	return form(huh.NewGroup(
		huh.NewSelect[string]().
			Title("How should Cloudify be reachable?").
			Description("You can switch to Cloudflare later from the console's Settings.").
			Options(
				huh.NewOption("On my own domain over HTTPS, through Cloudflare  (recommended)", modeCloudflare),
				huh.NewOption("Only on my local network  (no domain, plain HTTP)", modeLAN),
			).
			Value(&w.mode),
	)).Run()
}

func (w *wizard) askToken() error {
	fmt.Println()
	fmt.Println(sTitle.Render("  Cloudflare API token"))
	fmt.Println(sMuted.Render("  Cloudify uses it to create a secure tunnel and DNS records — no open ports needed."))
	fmt.Println(sMuted.Render("  It is stored encrypted on your servers and never leaves them."))
	fmt.Println()
	fmt.Println("  1. Open this link (the form is pre-filled):")
	fmt.Println("     " + sAcc.Render(cloudflare.TokenTemplateURL))
	fmt.Println("  2. Check it has these permissions, add any that are missing:")
	for _, s := range cloudflare.RequiredScopes {
		fmt.Println("       • " + s)
	}
	fmt.Println(sMuted.Render("     Zone resources: all zones (or just the domains you want to use)."))
	fmt.Println("  3. Create the token and paste it below.")
	fmt.Println()
	for {
		w.token = ""
		err := form(huh.NewGroup(huh.NewInput().
			Title("Paste your Cloudflare API token").
			EchoMode(huh.EchoModePassword).
			Validate(func(s string) error {
				s = strings.TrimSpace(s)
				if len(s) < 30 || strings.ContainsAny(s, " \t") {
					return errors.New("that does not look like an API token (they are about 40 characters)")
				}
				return nil
			}).
			Value(&w.token))).Run()
		if err != nil {
			return err
		}
		w.token = strings.TrimSpace(w.token)
		w.cf = cloudflare.New(w.token)
		var acc *cloudflare.Access
		var verr error
		_ = spinner.New().Title(" Checking what the token can do…").Action(func() { acc, verr = w.cf.CheckAccess(w.ctx) }).Run()
		problem := ""
		switch {
		case verr != nil:
			fmt.Println(errLine("Cloudflare rejected the token: " + verr.Error()))
			problem = "token"
		default:
			fmt.Println(okLine("Token is valid"))
			if acc.ZonesErr != nil {
				fmt.Println(errLine(`Cannot read your domains — add "Zone → Zone → Read"`))
				problem = "zones"
			} else {
				names := make([]string, 0, len(acc.Zones))
				for _, z := range acc.Zones {
					names = append(names, z.Name)
				}
				shown := strings.Join(names, ", ")
				if len(names) > 4 {
					shown = strings.Join(names[:4], ", ") + fmt.Sprintf(" +%d more", len(names)-4)
				}
				fmt.Println(okLine(fmt.Sprintf("Can see %d domain(s): %s", len(names), shown)))
				w.zones = acc.Zones
			}
			if acc.ZonesErr == nil && acc.TunnelsErr != nil {
				fmt.Println(errLine(`Cannot manage tunnels — add "Account → Cloudflare Tunnel → Edit"`))
				problem = "tunnel"
			} else if acc.ZonesErr == nil {
				fmt.Println(okLine("Can manage Cloudflare Tunnels"))
			}
		}
		if problem == "" {
			fmt.Println()
			return nil
		}
		next := "retry"
		if err := form(huh.NewGroup(huh.NewSelect[string]().
			Title("What would you like to do?").
			Options(
				huh.NewOption("Paste a different or updated token", "retry"),
				huh.NewOption("Use local network only for now", "lan"),
				huh.NewOption("Quit setup", "quit"),
			).Value(&next))).Run(); err != nil {
			return err
		}
		switch next {
		case "lan":
			w.mode, w.cf, w.token = modeLAN, nil, ""
			return nil
		case "quit":
			return errQuit
		}
	}
}

var labelChars = func(r rune) bool { return r == '-' || r == '.' || unicode.IsDigit(r) || (r >= 'a' && r <= 'z') }

func (w *wizard) askDomain() error {
	sort.Slice(w.zones, func(i, j int) bool { return w.zones[i].Name < w.zones[j].Name })
	opts := make([]huh.Option[string], 0, len(w.zones))
	for _, z := range w.zones {
		label := z.Name
		if z.Status != "" && z.Status != "active" {
			label += sMuted.Render("  (" + z.Status + ")")
		}
		opts = append(opts, huh.NewOption(label, z.Name))
	}
	if len(w.zones) > 0 {
		w.zone = w.zones[0].Name
	}
	for {
		err := form(
			huh.NewGroup(huh.NewSelect[string]().
				Title("Which domain should host the console?").
				Description("Pods can later be published on any of your domains.").
				Options(opts...).Height(min(len(opts)+2, 12)).Filtering(len(opts) > 8).
				Value(&w.zone)),
			huh.NewGroup(huh.NewInput().
				Title("Console address").
				DescriptionFunc(func() string {
					return "Your console will be at " + sAcc.Render("https://"+strings.Trim(strings.ToLower(strings.TrimSpace(w.sub)), ".")+"."+w.zone)
				}, &w.sub).
				Validate(func(s string) error {
					s = strings.Trim(strings.ToLower(strings.TrimSpace(s)), ".")
					if s == "" {
						return errors.New("enter a subdomain, e.g. console")
					}
					for _, r := range s {
						if !labelChars(r) {
							return errors.New("use lowercase letters, digits, dashes and dots")
						}
					}
					return nil
				}).
				Value(&w.sub)),
		).Run()
		if err != nil {
			return err
		}
		w.sub = strings.Trim(strings.ToLower(strings.TrimSpace(w.sub)), ".")
		w.host = w.sub + "." + w.zone
		ok, err := w.checkHostFree()
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
	}
}

// checkHostFree warns before replacing an existing DNS record.
func (w *wizard) checkHostFree() (bool, error) {
	var zoneID string
	for _, z := range w.zones {
		if z.Name == w.zone {
			zoneID = z.ID
		}
	}
	recs, err := w.cf.ListDNS(w.ctx, zoneID, w.host, "")
	if err != nil || len(recs) == 0 {
		return true, nil // cannot tell or free: go ahead
	}
	r := recs[0]
	if r.Type == "CNAME" && strings.HasSuffix(r.Content, ".cfargotunnel.com") {
		fmt.Println(warnLine(w.host + " already points at a Cloudflare tunnel; it will be reused for Cloudify."))
		return true, nil
	}
	replace := false
	if err := form(huh.NewGroup(huh.NewConfirm().
		Title(fmt.Sprintf("%s already exists (%s → %s)", w.host, r.Type, r.Content)).
		Description("Replace it so it points to Cloudify? Whatever it serves today will stop working.").
		Affirmative("Replace it").Negative("Choose another name").
		Value(&replace))).Run(); err != nil {
		return false, err
	}
	return replace, nil
}

// passwordHint rates a password in plain words.
func passwordHint(p string) string {
	if len(p) == 0 {
		return "At least 10 characters. A few random words make a strong password."
	}
	classes := 0
	for _, f := range []func(rune) bool{unicode.IsLower, unicode.IsUpper, unicode.IsDigit, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }} {
		for _, r := range p {
			if f(r) {
				classes++
				break
			}
		}
	}
	switch {
	case len(p) < 10:
		return fmt.Sprintf("Too short: %d more character(s) needed.", 10-len(p))
	case len(p) >= 16 || (len(p) >= 12 && classes >= 3):
		return lipgloss.NewStyle().Foreground(cOK).Render("Strong password.")
	default:
		return lipgloss.NewStyle().Foreground(cWarn).Render("OK — longer is stronger.")
	}
}

func (w *wizard) askOwner() error {
	fmt.Println()
	var repeat string
	return form(huh.NewGroup(
		huh.NewNote().Title("Owner account").
			Description("The owner can do everything. There is no public sign-up: you create\naccounts (or one-time invite links) for everyone else in the console."),
		huh.NewInput().Title("Username").Placeholder("e.g. admin").
			Validate(func(s string) error {
				if !auth.ValidUsername(strings.ToLower(strings.TrimSpace(s))) {
					return errors.New("2-32 characters: lowercase letters, digits, '.', '_' or '-'")
				}
				return nil
			}).Value(&w.user),
		huh.NewInput().Title("Password").EchoMode(huh.EchoModePassword).
			DescriptionFunc(func() string { return passwordHint(w.pass) }, &w.pass).
			Validate(auth.ValidatePassword).Value(&w.pass),
		huh.NewInput().Title("Repeat password").EchoMode(huh.EchoModePassword).
			Validate(func(s string) error {
				if s != w.pass {
					return errors.New("the passwords do not match")
				}
				return nil
			}).Value(&repeat),
	)).Run()
}

func (w *wizard) consoleURL() string {
	if w.mode == modeCloudflare {
		return "https://" + w.host
	}
	ip := hardware.PrimaryIPv4()
	if ip == "" {
		ip = "<this-server>"
	}
	return "http://" + ip + ":7080"
}

func (w *wizard) review() error {
	w.user = strings.ToLower(strings.TrimSpace(w.user))
	rows := [][2]string{
		{"Server", w.hw.Hostname},
		{"Console", sAcc.Render(w.consoleURL())},
		{"Owner", w.user + sMuted.Render("  (two-factor setup on first sign-in)")},
	}
	if w.mode == modeCloudflare {
		rows = append(rows,
			[2]string{"Cloudflare", "creates a tunnel and a DNS record for " + w.host},
			[2]string{"Open ports", "none — traffic comes in through the tunnel"})
	} else {
		rows = append(rows, [2]string{"Network", "plain HTTP on your LAN, port 7080 " + sMuted.Render("(passkeys need HTTPS)")})
	}
	var b strings.Builder
	for _, r := range rows {
		fmt.Fprintf(&b, "%s  %s\n", sMuted.Render(fmt.Sprintf("%-11s", r[0])), r[1])
	}
	fmt.Println()
	fmt.Println(sPanel.Render(sTitle.Render("Ready to set up") + "\n\n" + strings.TrimRight(b.String(), "\n")))
	go_ := true
	if err := form(huh.NewGroup(huh.NewConfirm().Title("Set up Cloudify now?").
		Affirmative("Set up").Negative("Cancel").Value(&go_))).Run(); err != nil {
		return err
	}
	if !go_ {
		return errQuit
	}
	return nil
}

func (w *wizard) apply() error {
	fmt.Println()
	if moved := setAsideIncomplete(w.dataDir); moved != "" {
		fmt.Println(warnLine("An earlier, unfinished setup was moved to " + moved))
	}
	cfg := core.Config{NodeID: ids.New(), DataDir: w.dataDir, PeerListen: ":7443"}
	if w.mode == modeLAN {
		cfg.Listen = "0.0.0.0:7080"
	}
	cfg.Defaults()
	cfg.UpdateKeys = append(cfg.UpdateKeys, extraKeysFromEnv()...)
	var node *daemon.Node
	var e *edge.Module
	steps := []struct {
		title string
		when  bool
		fn    func() error
	}{
		{"Creating this server's identity and encryption keys", true, func() error {
			var err error
			node, err = daemon.Build(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err != nil {
				return err
			}
			if err := node.Core.Init(); err != nil {
				return err
			}
			e = node.Core.Module("edge").(*edge.Module)
			e.NoTunnel = true // the service starts the connector
			return nil
		}},
		{"Checking the container runtime", true, func() error {
			if _, err := os.Stat("/run/containerd/containerd.sock"); err != nil {
				return errors.New("containerd is not running (try: sudo systemctl start containerd)")
			}
			return nil
		}},
		{"Storing the Cloudflare token (encrypted)", w.mode == modeCloudflare, func() error {
			_, err := e.SaveToken(w.ctx, w.token)
			return err
		}},
		{"Creating your owner account", true, func() error {
			_, err := node.Auth.CreateUser(auth.CreateUserInput{Username: w.user, Password: w.pass, Owner: true})
			return err
		}},
		{"Creating the Cloudflare tunnel and DNS for " + w.host, w.mode == modeCloudflare, func() error {
			return e.Configure(w.ctx, w.host)
		}},
		{"Saving the configuration", true, func() error {
			_ = node.Core.Store.Put("settings", "cluster", map[string]any{"name": w.hw.Hostname})
			node.Core.Store.Close()
			return cfg.Save(w.cfgPath)
		}},
		{"Starting Cloudify", w.start, func() error {
			if out, err := exec.Command("systemctl", "enable", "--now", "cloudifyd").CombinedOutput(); err != nil {
				return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
			}
			fsutil.SyncAll() // the enable symlink must survive a crash right after setup
			return nil
		}},
	}
	for _, s := range steps {
		if !s.when {
			continue
		}
		if err := task(s.title, s.fn); err != nil {
			return err
		}
	}
	reachable := true
	if w.start {
		check := "http://127.0.0.1:7080/api/v1/healthz"
		title, doneText := "Waiting for Cloudify to answer", "Cloudify is answering"
		limit := 45 * time.Second
		if w.mode == modeCloudflare {
			check, limit = "https://"+w.host+"/api/v1/healthz", 3*time.Minute
			title, doneText = "Waiting for "+w.host+" to come online (DNS + tunnel)", w.host+" is online"
		}
		_ = spinner.New().Title(" " + title + "…").Action(func() { reachable = waitHTTP(check, limit) }).Run()
		if reachable {
			fmt.Println(okLine(doneText))
		} else {
			fmt.Println(warnLine("Not confirmed from this server yet. Try the address in your browser; new DNS names can take a few minutes."))
		}
	}
	w.done(reachable)
	return nil
}

func (w *wizard) done(reachable bool) {
	url := w.consoleURL()
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n", lipgloss.NewStyle().Foreground(cOK).Bold(true).Render("✓ Cloudify is ready"))
	row := func(k, v string) { fmt.Fprintf(&b, "%s  %s\n", sMuted.Render(fmt.Sprintf("%-12s", k)), v) }
	row("Console", sAcc.Bold(true).Render(url))
	row("Sign in as", w.user+sMuted.Render("  — you'll set up two-factor authentication first"))
	b.WriteString("\n")
	row("CLI", "curl -fsSL "+url+"/cli.sh | sh")
	row("CLI Windows", "irm "+url+"/cli.ps1 | iex")
	row("Add servers", "Console → Nodes → Add server")
	row("Logs", "journalctl -u cloudifyd -f")
	if !reachable {
		b.WriteString("\n" + sMuted.Render("If it does not open yet, give DNS a few minutes. Cloudify keeps the tunnel running."))
	}
	fmt.Println()
	fmt.Println(sBox.Render(strings.TrimRight(b.String(), "\n")))
	fmt.Println()
}

// waitHTTP polls url until it answers 200. A brand-new hostname is looked up
// through Cloudflare's resolvers directly, alternating with the system one:
// the server's local resolver often cached "no such name" from a lookup made
// before the record existed and keeps answering that for up to the zone's
// negative TTL (often 30 minutes), even though browsers elsewhere already
// reach the console.
func waitHTTP(url string, timeout time.Duration) bool {
	direct := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		c, err := d.DialContext(ctx, network, "1.1.1.1:53")
		if err != nil {
			c, err = d.DialContext(ctx, network, "1.0.0.1:53")
		}
		return c, err
	}}
	client := func(r *net.Resolver) *http.Client {
		return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
			TLSClientConfig: &tls.Config{},
			DialContext:     (&net.Dialer{Timeout: 5 * time.Second, Resolver: r}).DialContext,
		}}
	}
	clients := []*http.Client{client(direct), client(nil)}
	deadline := time.Now().Add(timeout)
	for i := 0; time.Now().Before(deadline); i++ {
		if resp, err := clients[i%len(clients)].Get(url); err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return true
			}
		}
		time.Sleep(2 * time.Second)
	}
	return false
}
