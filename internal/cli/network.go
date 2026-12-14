package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/spf13/cobra"
)

// errSilent fails a command whose explanation was already printed.
var errSilent = errors.New("")

// ---- DNS conflicts ----

type dnsRecordView struct {
	ID      string         `json:"id"`
	Type    string         `json:"type"`
	Name    string         `json:"name"`
	Content string         `json:"content"`
	Data    map[string]any `json:"data"`
	Proxied bool           `json:"proxied"`
	Owner   string         `json:"owner"`
	Label   string         `json:"label"`
}

func (r dnsRecordView) value() string {
	if r.Type == "SRV" && r.Data != nil {
		return fmt.Sprintf("%v:%v", r.Data["target"], r.Data["port"])
	}
	return r.Content
}

func ownerText(r dnsRecordView) string {
	if r.Label != "" {
		return r.Label
	}
	return "not managed by Cloudify"
}

// explainDNSConflict prints the records behind a dns_conflict / dns_in_use
// error and how to resolve it.
func explainDNSConflict(err error) error {
	var ae *APIError
	if !errors.As(err, &ae) || (ae.Code != "dns_conflict" && ae.Code != "dns_in_use") || len(ae.Details) == 0 || flagJSON {
		return err
	}
	var d struct {
		Records []dnsRecordView `json:"records"`
	}
	_ = json.Unmarshal(ae.Details, &d)
	fmt.Fprintf(os.Stderr, "%s:\n", ae.Message)
	for _, r := range d.Records {
		fmt.Fprintf(os.Stderr, "  %-5s %s → %s  (%s)\n", r.Type, r.Name, r.value(), ownerText(r))
	}
	if ae.Code == "dns_conflict" {
		fmt.Fprintln(os.Stderr, "\nRun the same command with --replace-dns to replace them, or pick another hostname.")
	} else {
		fmt.Fprintln(os.Stderr, "\nThat hostname is in use by Cloudify; remove what uses it first or pick another hostname.")
	}
	return errSilent
}

// ---- cloudify forward ----

func forwardCmd() *cobra.Command {
	var address string
	cmd := &cobra.Command{
		Use:   "forward <pod> [LOCAL:]PORT",
		Short: "Reach a pod port from this computer (private, no public endpoint needed)",
		Long: `Opens PORT of a pod on this computer through your Cloudify login. Nothing is
published on the internet and no router or firewall changes are needed.`,
		Example: `  cloudify forward minecraft 25565          # then connect Minecraft to localhost
  cloudify forward db 15432:5432            # localhost:15432 → pod port 5432`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			pod := args[0]
			local, remote, err := parsePortPair(args[1])
			if err != nil {
				return err
			}
			c, err := client()
			if err != nil {
				return err
			}
			path := fmt.Sprintf("/pods/%s/forward?port=%d", pod, remote)
			// Probe once so mistakes (wrong pod, nothing listening) show now.
			ctx, cancel := context.WithTimeout(cmd.Context(), 20*time.Second)
			ws, err := c.WS(ctx, path)
			cancel()
			if err != nil {
				return fmt.Errorf("cannot reach %s port %d: %w", pod, remote, err)
			}
			ws.Close(websocket.StatusNormalClosure, "")
			ln, err := net.Listen("tcp", net.JoinHostPort(address, strconv.Itoa(local)))
			if err != nil {
				return fmt.Errorf("local port %d is busy (%v); pick another, e.g. cloudify forward %s %d:%d", local, err, pod, local+1, remote)
			}
			defer ln.Close()
			shown := address
			if address == "127.0.0.1" {
				shown = "localhost"
			}
			fmt.Printf("Forwarding %s:%d → %s:%d  (Ctrl+C to stop)\n", shown, local, pod, remote)
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stop()
			go func() { <-ctx.Done(); ln.Close() }()
			for {
				conn, err := ln.Accept()
				if err != nil {
					if ctx.Err() != nil {
						fmt.Println("\nStopped.")
						return nil
					}
					return err
				}
				go func() {
					defer conn.Close()
					wctx, cancel := context.WithTimeout(ctx, 20*time.Second)
					ws, err := c.WS(wctx, path)
					cancel()
					if err != nil {
						fmt.Fprintf(os.Stderr, "connection failed: %v\n", err)
						return
					}
					nc := websocket.NetConn(ctx, ws, websocket.MessageBinary)
					defer nc.Close()
					done := make(chan struct{}, 2)
					go func() { _, _ = io.Copy(nc, conn); _ = nc.Close(); done <- struct{}{} }()
					go func() { _, _ = io.Copy(conn, nc); done <- struct{}{} }()
					<-done
				}()
			}
		},
	}
	cmd.Flags().StringVar(&address, "address", "127.0.0.1", "local address to listen on (0.0.0.0 shares it with your network)")
	return cmd
}

func parsePortPair(s string) (local, remote int, err error) {
	l, r, ok := strings.Cut(s, ":")
	if !ok {
		r, l = s, s
	}
	local, err1 := strconv.Atoi(l)
	remote, err2 := strconv.Atoi(r)
	if err1 != nil || err2 != nil || local < 1 || local > 65535 || remote < 1 || remote > 65535 {
		return 0, 0, fmt.Errorf("invalid port %q (use PORT or LOCAL:PORT)", s)
	}
	return local, remote, nil
}

// ---- cloudify endpoints check ----

type endpointInfo struct {
	ID         string `json:"id"`
	Host       string `json:"host"`
	Kind       string `json:"kind"`
	Pod        string `json:"pod"`
	Port       int    `json:"port"`
	PublicPort int    `json:"publicPort"`
	SRV        string `json:"srv"`
	Status     struct {
		State       string `json:"state"`
		Message     string `json:"message"`
		ForwardHint string `json:"forwardHint"`
		PublicIP    string `json:"publicIp"`
		ViaName     string `json:"viaName"`
	} `json:"status"`
}

func endpointCheckCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "check <host>",
		Short: "Test an endpoint from this computer, like a visitor would",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			host := strings.ToLower(strings.TrimSuffix(args[0], "."))
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Endpoints []endpointInfo `json:"endpoints"`
			}
			if err := c.Do(cmd.Context(), "GET", "/endpoints", nil, &res); err != nil {
				return err
			}
			var ep *endpointInfo
			for i := range res.Endpoints {
				if res.Endpoints[i].Host == host {
					ep = &res.Endpoints[i]
				}
			}
			if ep == nil {
				return fmt.Errorf("no endpoint named %s (see: cloudify endpoints ls)", host)
			}
			return checkEndpoint(cmd.Context(), ep)
		},
	}
}

// publicResolver asks Cloudflare's DNS directly, bypassing local caches.
var publicResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, network, "1.1.1.1:53")
}}

func checkEndpoint(ctx context.Context, ep *endpointInfo) error {
	ok := func(f string, a ...any) { fmt.Printf("  ✓ "+f+"\n", a...) }
	bad := func(f string, a ...any) { fmt.Printf("  ✗ "+f+"\n", a...) }
	fmt.Printf("Checking %s (%s → pod %s:%d) from this computer\n", ep.Host, ep.Kind, ep.Pod, ep.Port)
	rctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	ips, err := publicResolver.LookupHost(rctx, ep.Host)
	cancel()
	if err != nil || len(ips) == 0 {
		bad("DNS: %s does not resolve yet (%v)", ep.Host, err)
		fmt.Println("    New records usually appear within a minute; check `cloudify dns ls` for the zone.")
		return errSilent
	}
	ok("DNS: %s → %s", ep.Host, strings.Join(ips, ", "))
	failed := false
	// This computer may still hold an old answer (e.g. right after an
	// existing record was replaced): that is what games and browsers use.
	rctx, cancel = context.WithTimeout(ctx, 6*time.Second)
	local, lerr := net.DefaultResolver.LookupHost(rctx, ep.Host)
	cancel()
	if lerr == nil && len(local) > 0 && !sameSet(local, ips) {
		bad("This computer still resolves %s to %s (an old, cached answer)", ep.Host, strings.Join(local, ", "))
		fmt.Println("    Clear it: Windows `ipconfig /flushdns`, macOS `sudo dscacheutil -flushcache`, then restart the game/browser.")
		failed = true
	}
	switch ep.Kind {
	case "http":
		hc := &http.Client{Timeout: 10 * time.Second}
		resp, err := hc.Get("https://" + ep.Host + "/")
		if err != nil {
			bad("HTTPS: %v", err)
			failed = true
		} else {
			resp.Body.Close()
			ok("HTTPS: answered %s", resp.Status)
		}
	case "tcp":
		if ep.SRV != "" {
			rctx, cancel := context.WithTimeout(ctx, 6*time.Second)
			_, srvs, err := publicResolver.LookupSRV(rctx, ep.SRV, "tcp", ep.Host)
			cancel()
			if err != nil || len(srvs) == 0 {
				bad("SRV _%s._tcp.%s missing (%v)", ep.SRV, ep.Host, err)
			} else {
				ok("SRV _%s._tcp.%s → %s:%d", ep.SRV, ep.Host, strings.TrimSuffix(srvs[0].Target, "."), srvs[0].Port)
			}
		}
		addr := net.JoinHostPort(ips[0], strconv.Itoa(ep.PublicPort))
		start := time.Now()
		conn, err := net.DialTimeout("tcp", addr, 6*time.Second)
		if err != nil {
			bad("TCP %s: %v", addr, err)
			failed = true
			break
		}
		ok("TCP %s: connected in %s", addr, time.Since(start).Round(time.Millisecond))
		if ep.SRV == "minecraft" || ep.Port == 25565 {
			if motd, err := minecraftStatus(conn, ep.Host, ep.PublicPort); err != nil {
				bad("Minecraft: no status reply (%v)", err)
				failed = true
			} else {
				ok("Minecraft: %s", motd)
			}
		}
		conn.Close()
	case "udp":
		fmt.Println("  · UDP cannot be tested generically; try it from your client.")
	}
	if failed {
		if ep.Status.Message != "" {
			fmt.Printf("\n  Server says: %s\n", ep.Status.Message)
		}
		if ep.Status.ForwardHint != "" {
			fmt.Printf("  %s\n", ep.Status.ForwardHint)
		}
		if ep.Kind != "udp" {
			fmt.Printf("  Private access works regardless: cloudify forward %s %d\n", ep.Pod, ep.Port)
		}
		return errSilent
	}
	fmt.Println("\nReachable from here.")
	return nil
}

// minecraftStatus performs a Server List Ping and summarises the reply.
func minecraftStatus(c net.Conn, host string, port int) (string, error) {
	_ = c.SetDeadline(time.Now().Add(6 * time.Second))
	varint := func(b *bytes.Buffer, v int) {
		var t [binary.MaxVarintLen32]byte
		b.Write(t[:binary.PutUvarint(t[:], uint64(uint32(v)))])
	}
	var p bytes.Buffer
	varint(&p, 0)
	varint(&p, 767)
	varint(&p, len(host))
	p.WriteString(host)
	_ = binary.Write(&p, binary.BigEndian, uint16(port))
	varint(&p, 1)
	var f bytes.Buffer
	varint(&f, p.Len())
	f.Write(p.Bytes())
	f.Write([]byte{1, 0})
	if _, err := c.Write(f.Bytes()); err != nil {
		return "", err
	}
	r := bufio.NewReader(c)
	if _, err := binary.ReadUvarint(r); err != nil {
		return "", err
	}
	if _, err := binary.ReadUvarint(r); err != nil { // packet id
		return "", err
	}
	n, err := binary.ReadUvarint(r)
	if err != nil || n > 1<<20 {
		return "", errors.New("bad reply")
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return "", err
	}
	var st struct {
		Version struct {
			Name string `json:"name"`
		} `json:"version"`
		Players struct {
			Online int `json:"online"`
			Max    int `json:"max"`
		} `json:"players"`
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return "", err
	}
	return fmt.Sprintf("version %s, %d/%d players online", st.Version.Name, st.Players.Online, st.Players.Max), nil
}

// ---- cloudify dns ----

func dnsCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "dns", Short: "See, add and clean up DNS records in your Cloudflare zones"}
	ls := &cobra.Command{
		Use:   "ls [zone]",
		Short: "List zones, or the records of one zone and who owns them",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			if len(args) == 0 {
				var res struct {
					Zones []struct{ ID, Name string } `json:"zones"`
				}
				if err := c.Do(cmd.Context(), "GET", "/dns", nil, &res); err != nil {
					return err
				}
				return output(res, func() {
					w := table("ZONE", "ID")
					for _, z := range res.Zones {
						fmt.Fprintf(w, "%s\t%s\n", z.Name, z.ID)
					}
					w.Flush()
				})
			}
			var res struct {
				Records []dnsRecordView `json:"records"`
			}
			if err := c.Do(cmd.Context(), "GET", "/dns/"+args[0], nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				w := table("ID", "TYPE", "NAME", "VALUE", "OWNER")
				orphans := 0
				for _, r := range res.Records {
					owner := r.Label
					if r.Owner == "" {
						owner = "-"
					}
					if r.Owner == "orphan" {
						orphans++
						owner = "orphan: " + r.Label
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", r.ID, r.Type, r.Name, truncate(r.value(), 48), owner)
				}
				w.Flush()
				if orphans > 0 {
					fmt.Printf("\n%d record(s) left over by Cloudify. Remove them with: cloudify dns cleanup %s\n", orphans, args[0])
				}
			})
		},
	}
	rm := &cobra.Command{
		Use:   "rm <zone> <record-id>",
		Short: "Delete a record (records in use by Cloudify are protected)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			return c.Do(cmd.Context(), "DELETE", "/dns/"+args[0]+"/records/"+args[1], nil, nil)
		},
	}
	cleanup := &cobra.Command{
		Use:   "cleanup <zone>",
		Short: "Delete records Cloudify created for things that no longer exist",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Removed []string `json:"removed"`
			}
			if err := c.Do(cmd.Context(), "POST", "/dns/"+args[0]+"/cleanup", nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				if len(res.Removed) == 0 {
					fmt.Println("Nothing to clean up.")
				}
				for _, r := range res.Removed {
					fmt.Println("removed", r)
				}
			})
		},
	}
	var priority, ttl int
	var proxied bool
	add := &cobra.Command{
		Use:   "add <zone> <TXT|MX|CNAME|A|AAAA> <name> <value>",
		Short: "Add a record (mail, domain verification, …): not proxied unless --proxied",
		Long: `Adds a record to one of your Cloudflare zones. The name is "@" for the zone itself,
a label such as "_dmarc" or "sel._domainkey", or a full name. Adding a record that
already exists changes nothing. Records you add are yours: Cloudify never changes
them, and "cloudify dns rm" deletes them.`,
		Example: `  cloudify dns add example.com TXT @ "v=spf1 include:_spf.tem.scaleway.com -all"
  cloudify dns add example.com TXT _dmarc "v=DMARC1; p=none"
  cloudify dns add example.com TXT sel._domainkey "v=DKIM1; k=rsa; p=MIIB…"
  cloudify dns add example.com MX @ mx.example.net --priority 10
  cloudify dns add example.com CNAME www example.github.io`,
		Args: cobra.ExactArgs(4),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			body := map[string]any{"type": args[1], "name": args[2], "content": args[3], "ttl": ttl, "proxied": proxied}
			if cmd.Flags().Changed("priority") {
				body["priority"] = priority
			}
			var res struct {
				Record struct {
					ID       string `json:"id"`
					Type     string `json:"type"`
					Name     string `json:"name"`
					Content  string `json:"content"`
					Priority *int   `json:"priority"`
				} `json:"record"`
				Existed bool `json:"existed"`
			}
			if err := c.Do(cmd.Context(), "POST", "/dns/"+args[0]+"/records", body, &res); err != nil {
				return err
			}
			return output(res, func() {
				verb := "Added"
				if res.Existed {
					verb = "Already there:"
				}
				p := ""
				if res.Record.Priority != nil {
					p = fmt.Sprintf(" (priority %d)", *res.Record.Priority)
				}
				fmt.Printf("%s %s %s → %s%s\n", verb, res.Record.Type, res.Record.Name, res.Record.Content, p)
			})
		},
	}
	add.Flags().IntVar(&priority, "priority", 10, "MX priority (lower is preferred)")
	add.Flags().IntVar(&ttl, "ttl", 0, "time to live in seconds (default: automatic)")
	add.Flags().BoolVar(&proxied, "proxied", false, "send traffic through Cloudflare (A, AAAA and CNAME only)")
	cmd.AddCommand(ls, add, rm, cleanup)
	return cmd
}

func sameSet(a, b []string) bool {
	seen := map[string]bool{}
	for _, x := range a {
		seen[x] = true
	}
	for _, x := range b {
		if !seen[x] {
			return false
		}
	}
	return len(a) > 0 && len(b) > 0 && len(seen) == len(b)
}
