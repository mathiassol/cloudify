package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

type podStatus struct {
	Phase     string     `json:"phase"`
	Message   string     `json:"message"`
	IP        string     `json:"ip"`
	StartedAt *time.Time `json:"startedAt"`
	Restarts  int        `json:"restarts"`
}

type podView struct {
	Name        string            `json:"name"`
	Node        string            `json:"node"`
	NodeName    string            `json:"nodeName"`
	Isolation   string            `json:"isolation"`
	Image       string            `json:"image"`
	Desired     string            `json:"desired"`
	MemoryMB    int               `json:"memoryMB"`
	CPU         float64           `json:"cpu"`
	Env         map[string]string `json:"env"`
	Template    string            `json:"template"`
	Ports       []map[string]any  `json:"ports"`
	Volumes     []map[string]any  `json:"volumes"`
	Status      podStatus         `json:"status"`
	Health      *podHealth        `json:"health"`
	Project     string            `json:"project"`
	Environment string            `json:"environment"`
	Aliases     []string          `json:"aliases"`
	CreatedAt   time.Time         `json:"createdAt"`
	NodeOnline  bool              `json:"nodeOnline"`
}

// specKeys are the user-editable fields of a pod spec. Commands that change
// one setting send the whole spec back, so every field must be listed here.
var specKeys = []string{"name", "description", "isolation", "image", "command", "workingDir", "env", "cpu", "memoryMB", "diskGB",
	"volumes", "ports", "secrets", "restart", "labels", "template", "templateParams", "snapshots", "healthCheck",
	"project", "environment", "aliases", "entrypoint", "args", "user", "shmMB", "files", "advanced", "replicas", "placement", "clusterService", "console", "query", "install", "configFiles", "stopCommand"}

func podsCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "pods", Aliases: []string{"pod", "p"}, Short: "Manage pods"}
	cmd.AddCommand(podsLs(), podsGet(), podsCreate(), podsEdit(), podAction("start"), podAction("stop"), podAction("restart"), podsRm(), podsStats(), podsWait(), podsHealthCmd(), podsMove())
	return cmd
}

func podsLs() *cobra.Command {
	return &cobra.Command{
		Use: "ls", Aliases: []string{"list"}, Short: "List pods",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Pods []podView `json:"pods"`
			}
			if err := c.Do(cmd.Context(), "GET", "/pods", nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				if len(res.Pods) == 0 {
					fmt.Println("No pods yet. Try: cloudify templates ls")
					return
				}
				w := table("NAME", "STATUS", "ISOLATION", "NODE", "IMAGE", "IP", "AGE")
				for _, p := range res.Pods {
					st := p.Status.Phase
					if p.Status.Message != "" && st != "running" {
						st += " (" + truncate(p.Status.Message, 40) + ")"
					}
					if st == "running" && p.Health != nil && p.Health.Status != "healthy" {
						st += ", " + healthLabel(p.Health)
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", p.Name, st, p.Isolation, p.NodeName, truncate(p.Image, 40), p.Status.IP, ago(p.CreatedAt))
				}
				w.Flush()
			})
		},
	}
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n-1] + "…"
	}
	return s
}

func podsGet() *cobra.Command {
	return &cobra.Command{
		Use: "get <pod>", Short: "Show a pod", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Pod json.RawMessage `json:"pod"`
			}
			if err := c.Do(cmd.Context(), "GET", "/pods/"+args[0], nil, &res); err != nil {
				return err
			}
			if flagJSON {
				return printJSON(res.Pod)
			}
			var tree any
			_ = json.Unmarshal(res.Pod, &tree)
			b, _ := yaml.Marshal(tree)
			os.Stdout.Write(b)
			return nil
		},
	}
}

// specFlags are shared by create and edit.
type specFlags struct {
	file, image, isolation, node, restart, workdir, cmdline, desc string
	env, volumes, ports, secrets                                  []string
	cpu                                                           float64
	memory, disk, replicas                                        int
	noStart                                                       bool
	health                                                        string
	project, environment                                          string
	aliases                                                       []string
	needsLabels                                                   []string
	pin, clusterService, console                                  bool
	query                                                         string
	spread                                                        string
	// Advanced container options (need the pods.advanced permission).
	privileged, hostNetwork, readOnly, init              bool
	seccompUnconfined                                    bool
	capAdd, capDrop, devices, sysctls, ulimits, addHosts []string
	gpus                                                 string
}

func (f *specFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVarP(&f.file, "file", "f", "", "pod spec YAML/JSON file ('-' for stdin)")
	cmd.Flags().StringVar(&f.image, "image", "", "container image (or OS image for VMs: ubuntu-24.04, debian-12, …)")
	cmd.Flags().StringVar(&f.isolation, "isolation", "", "container | sandbox (gVisor) | vm (KVM)")
	cmd.Flags().StringVar(&f.node, "node", "", "node name or id (default: auto)")
	cmd.Flags().StringVar(&f.restart, "restart", "", "always | on-failure | never")
	cmd.Flags().StringVar(&f.workdir, "workdir", "", "working directory")
	cmd.Flags().StringVar(&f.cmdline, "command", "", "command to run (shell string, runs via /bin/sh -c)")
	cmd.Flags().StringVar(&f.desc, "description", "", "description")
	cmd.Flags().StringArrayVarP(&f.env, "env", "e", nil, "environment KEY=VALUE (repeatable)")
	cmd.Flags().StringArrayVarP(&f.volumes, "volume", "v", nil, "persistent volume name:/path or /path (repeatable)")
	cmd.Flags().StringArrayVarP(&f.ports, "port", "p", nil, "port the app listens on, e.g. 8080 or 25565/tcp or 24454/udp (repeatable)")
	cmd.Flags().StringArrayVar(&f.secrets, "secret", nil, "inject secret NAME[:ENV] (repeatable)")
	cmd.Flags().Float64Var(&f.cpu, "cpu", 0, "CPU cores limit")
	cmd.Flags().IntVar(&f.memory, "memory", 0, "memory limit in MB")
	cmd.Flags().StringArrayVar(&f.needsLabels, "needs-label", nil, "run only on servers with this label KEY=VALUE (repeatable; set labels with cloudify nodes label)")
	cmd.Flags().BoolVar(&f.pin, "pin", false, "keep the pod on its server: draining and failover leave it there")
	cmd.Flags().BoolVar(&f.clusterService, "cluster-service", false, "reachable from every pod and server as <name>.cluster.internal (e.g. a registry)")
	cmd.Flags().BoolVar(&f.console, "console", false, "game servers: commands can be typed into the program (cloudify console)")
	cmd.Flags().StringVar(&f.query, "query", "", "game servers: ask for players with PROTOCOL:PORT, e.g. minecraft:25565 or source:27015 ('off' removes it)")
	cmd.Flags().StringVar(&f.spread, "spread", "", "spread group: pods of the same group prefer different servers")
	cmd.Flags().IntVar(&f.replicas, "replicas", 0, "run this many copies spread over the servers (each with its own volumes; endpoints balance over them)")
	cmd.Flags().IntVar(&f.disk, "disk", 0, "disk size in GB (VMs)")
	cmd.Flags().BoolVar(&f.noStart, "no-start", false, "create without starting")
	cmd.Flags().StringVar(&f.project, "project", "", "project to put the pod in (its pods reach each other by name)")
	cmd.Flags().StringVar(&f.environment, "env-name", "", "project environment (default production)")
	cmd.Flags().StringArrayVar(&f.aliases, "alias", nil, "name other pods in the project use for this one, e.g. db (repeatable)")
	cmd.Flags().StringVar(&f.health, "health", "", "health check: http:PORT/PATH, tcp:PORT, cmd:COMMAND or off (see: cloudify pods health)")
	// Advanced options: they weaken isolation, so they need their own permission.
	cmd.Flags().BoolVar(&f.privileged, "privileged", false, "advanced: every capability and all host devices")
	cmd.Flags().BoolVar(&f.seccompUnconfined, "seccomp-unconfined", false, "advanced: no seccomp filter (for apps that need system calls Docker's default profile blocks)")
	cmd.Flags().BoolVar(&f.hostNetwork, "host-network", false, "advanced: use the server's network instead of a private one")
	cmd.Flags().StringArrayVar(&f.capAdd, "cap-add", nil, "advanced: add a Linux capability, e.g. NET_ADMIN (repeatable)")
	cmd.Flags().StringArrayVar(&f.capDrop, "cap-drop", nil, "advanced: drop a Linux capability, or ALL (repeatable)")
	cmd.Flags().StringArrayVar(&f.devices, "device", nil, "advanced: host device, e.g. /dev/dri or /dev/ttyUSB0:/dev/ttyACM0 (repeatable)")
	cmd.Flags().StringVar(&f.gpus, "gpus", "", "advanced: nvidia to give it all NVIDIA GPUs (needs the NVIDIA container toolkit)")
	cmd.Flags().StringArrayVar(&f.sysctls, "sysctl", nil, "advanced: kernel setting KEY=VALUE, e.g. net.core.somaxconn=1024 (repeatable)")
	cmd.Flags().StringArrayVar(&f.ulimits, "ulimit", nil, "advanced: resource limit NAME=SOFT[:HARD], e.g. nofile=4096:8192 (repeatable)")
	cmd.Flags().StringArrayVar(&f.addHosts, "add-host", nil, "advanced: /etc/hosts entry NAME:IP (repeatable)")
	cmd.Flags().BoolVar(&f.readOnly, "read-only", false, "advanced: read-only root filesystem (volumes stay writable)")
	cmd.Flags().BoolVar(&f.init, "init", false, "advanced: run an init as process 1 that reaps zombie processes")
}

// advanced merges the advanced-option flags into spec["advanced"].
func (f *specFlags) advanced(cmd *cobra.Command, spec map[string]any) error {
	adv, _ := spec["advanced"].(map[string]any)
	if adv == nil {
		adv = map[string]any{}
	}
	changed := false
	set := func(flag, key string, v any) {
		if cmd.Flags().Changed(flag) {
			adv[key], changed = v, true
		}
	}
	set("privileged", "privileged", f.privileged)
	set("host-network", "hostNetwork", f.hostNetwork)
	set("cap-add", "capAdd", f.capAdd)
	set("cap-drop", "capDrop", f.capDrop)
	set("device", "devices", f.devices)
	set("gpus", "gpus", f.gpus)
	set("add-host", "extraHosts", f.addHosts)
	set("read-only", "readOnlyRootFS", f.readOnly)
	set("init", "init", f.init)
	set("seccomp-unconfined", "seccompUnconfined", f.seccompUnconfined)
	if cmd.Flags().Changed("sysctl") {
		m := map[string]string{}
		for _, kv := range f.sysctls {
			k, v, ok := strings.Cut(kv, "=")
			if !ok {
				return fmt.Errorf("--sysctl %q: use KEY=VALUE", kv)
			}
			m[k] = v
		}
		adv["sysctls"], changed = m, true
	}
	if cmd.Flags().Changed("ulimit") {
		m := map[string]map[string]int64{}
		for _, s := range f.ulimits {
			name, soft, hard, err := parseUlimit(s)
			if err != nil {
				return err
			}
			m[name] = map[string]int64{"soft": soft, "hard": hard}
		}
		adv["ulimits"], changed = m, true
	}
	if changed {
		spec["advanced"] = adv
	}
	return nil
}

// build merges the file spec with flags into a spec map.
func (f *specFlags) build(cmd *cobra.Command, base map[string]any) (map[string]any, error) {
	spec := base
	if spec == nil {
		spec = map[string]any{}
	}
	if f.file != "" {
		var b []byte
		var err error
		if f.file == "-" {
			b, err = readAll(os.Stdin)
		} else {
			b, err = os.ReadFile(f.file)
		}
		if err != nil {
			return nil, err
		}
		var fileSpec map[string]any
		if err := yaml.Unmarshal(b, &fileSpec); err != nil {
			return nil, fmt.Errorf("parse %s: %w", f.file, err)
		}
		for k, v := range fileSpec {
			spec[k] = v
		}
	}
	set := func(name, key string, v any) {
		if cmd.Flags().Changed(name) {
			spec[key] = v
		}
	}
	set("image", "image", f.image)
	set("isolation", "isolation", f.isolation)
	set("node", "node", f.node)
	set("restart", "restart", f.restart)
	set("workdir", "workingDir", f.workdir)
	set("description", "description", f.desc)
	set("cpu", "cpu", f.cpu)
	set("memory", "memoryMB", f.memory)
	set("disk", "diskGB", f.disk)
	set("replicas", "replicas", f.replicas)
	if cmd.Flags().Changed("cluster-service") {
		spec["clusterService"] = f.clusterService
	}
	if cmd.Flags().Changed("console") {
		spec["console"] = f.console
	}
	if cmd.Flags().Changed("query") {
		if f.query == "off" || f.query == "" {
			delete(spec, "query")
		} else {
			proto, port, ok := strings.Cut(f.query, ":")
			n, err := strconv.Atoi(port)
			if !ok || err != nil {
				return nil, fmt.Errorf("--query takes PROTOCOL:PORT, e.g. minecraft:25565")
			}
			spec["query"] = map[string]any{"protocol": proto, "port": n}
		}
	}
	if cmd.Flags().Changed("needs-label") || cmd.Flags().Changed("pin") || cmd.Flags().Changed("spread") {
		pl := map[string]any{}
		if old, ok := spec["placement"].(map[string]any); ok {
			for k, v := range old {
				pl[k] = v
			}
		}
		if cmd.Flags().Changed("needs-label") {
			labels := map[string]string{}
			for _, kv := range f.needsLabels {
				k, v, ok := strings.Cut(kv, "=")
				if !ok || k == "" {
					return nil, fmt.Errorf("--needs-label wants KEY=VALUE, got %q", kv)
				}
				labels[k] = v
			}
			pl["labels"] = labels
		}
		if cmd.Flags().Changed("pin") {
			pl["pin"] = f.pin
		}
		if cmd.Flags().Changed("spread") {
			pl["spread"] = f.spread
		}
		spec["placement"] = pl
	}
	if cmd.Flags().Changed("command") {
		spec["command"] = []string{"/bin/sh", "-c", f.cmdline}
	}
	if cmd.Flags().Changed("project") {
		spec["project"] = f.project
	}
	if cmd.Flags().Changed("env-name") {
		spec["environment"] = f.environment
	}
	if cmd.Flags().Changed("alias") {
		spec["aliases"] = f.aliases
	}
	if err := f.advanced(cmd, spec); err != nil {
		return nil, err
	}
	if cmd.Flags().Changed("health") {
		hc, err := parseHealth(f.health)
		if err != nil {
			return nil, err
		}
		spec["healthCheck"] = hc
	}
	if len(f.env) > 0 {
		env := map[string]any{}
		if old, ok := spec["env"].(map[string]any); ok {
			env = old
		}
		kv, err := parseKV(f.env)
		if err != nil {
			return nil, err
		}
		for k, v := range kv {
			if v == "" {
				delete(env, k)
			} else {
				env[k] = v
			}
		}
		spec["env"] = env
	}
	if len(f.volumes) > 0 {
		var vols []map[string]string
		for _, v := range f.volumes {
			name, path, ok := strings.Cut(v, ":")
			if !ok {
				path, name = name, ""
			}
			vols = append(vols, map[string]string{"name": name, "path": path})
		}
		spec["volumes"] = vols
	}
	if len(f.ports) > 0 {
		var ports []map[string]any
		for _, p := range f.ports {
			num, proto, _ := strings.Cut(p, "/")
			n, err := strconv.Atoi(num)
			if err != nil {
				return nil, fmt.Errorf("invalid port %q", p)
			}
			if proto == "" {
				proto = "tcp"
			}
			ports = append(ports, map[string]any{"port": n, "protocol": proto})
		}
		spec["ports"] = ports
	}
	if len(f.secrets) > 0 {
		var refs []map[string]string
		for _, s := range f.secrets {
			name, env, ok := strings.Cut(s, ":")
			if !ok {
				env = name
			}
			refs = append(refs, map[string]string{"name": name, "env": env})
		}
		spec["secrets"] = refs
	}
	return spec, nil
}

func podsCreate() *cobra.Command {
	var f specFlags
	cmd := &cobra.Command{
		Use: "create <name>", Short: "Create a pod from an image (see also: cloudify deploy)", Args: cobra.ExactArgs(1),
		Example: `  cloudify pods create web --image nginx:alpine -p 80 -v /usr/share/nginx/html
  cloudify pods create box --image ubuntu:24.04 --command "sleep infinity" -v /root
  cloudify pods create vm1 --isolation vm --image ubuntu-24.04 --cpu 2 --memory 4096 --disk 40`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			spec, err := f.build(cmd, nil)
			if err != nil {
				return err
			}
			spec["name"] = args[0]
			if f.noStart {
				spec["start"] = false
			}
			var res struct {
				Pod podView `json:"pod"`
			}
			if err := c.Do(cmd.Context(), "POST", "/pods", spec, &res); err != nil {
				return err
			}
			return output(res, func() {
				fmt.Printf("Created pod %s on %s. Watch it with: cloudify pods wait %s\n", res.Pod.Name, res.Pod.NodeName, res.Pod.Name)
			})
		},
	}
	f.register(cmd)
	return cmd
}

func podsEdit() *cobra.Command {
	var f specFlags
	cmd := &cobra.Command{
		Use: "edit <pod>", Short: "Change a pod's spec (restarts it)", Args: cobra.ExactArgs(1),
		Example: `  cloudify pods edit mc -e MEMORY=6G --memory 7168
  cloudify pods edit web --image nginx:1.27`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var cur struct {
				Pod map[string]any `json:"pod"`
			}
			if err := c.Do(cmd.Context(), "GET", "/pods/"+args[0], nil, &cur); err != nil {
				return err
			}
			base := map[string]any{}
			for _, k := range specKeys {
				if v, ok := cur.Pod[k]; ok && v != nil {
					base[k] = v
				}
			}
			spec, err := f.build(cmd, base)
			if err != nil {
				return err
			}
			var res struct {
				Pod podView `json:"pod"`
			}
			if err := c.Do(cmd.Context(), "PATCH", "/pods/"+args[0], spec, &res); err != nil {
				return err
			}
			return output(res, func() { fmt.Printf("Updated %s; it will restart with the new spec.\n", args[0]) })
		},
	}
	f.register(cmd)
	return cmd
}

func podAction(action string) *cobra.Command {
	return &cobra.Command{
		Use: action + " <pod>", Short: strings.ToUpper(action[:1]) + action[1:] + " a pod", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Pod podView `json:"pod"`
			}
			if err := c.Do(cmd.Context(), "POST", "/pods/"+args[0]+"/"+action, nil, &res); err != nil {
				return err
			}
			return output(res, func() { fmt.Printf("%s: %s requested\n", args[0], action) })
		},
	}
}

func podsRm() *cobra.Command {
	return &cobra.Command{
		Use: "rm <pod>", Aliases: []string{"delete"}, Short: "Delete a pod and all its data", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !confirm(fmt.Sprintf("Delete pod %s and ALL its data?", args[0])) {
				return fmt.Errorf("aborted (use --yes to confirm non-interactively)")
			}
			c, err := client()
			if err != nil {
				return err
			}
			if err := c.Do(cmd.Context(), "DELETE", "/pods/"+args[0], nil, nil); err != nil {
				return err
			}
			return outputCustom(map[string]any{"deleted": args[0]}, func() { fmt.Printf("Deleted %s\n", args[0]) })
		},
	}
}

func podsStats() *cobra.Command {
	return &cobra.Command{
		Use: "stats <pod>", Short: "Show CPU and memory usage", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var a, b struct {
				Running bool `json:"running"`
				Stats   struct {
					CPUSeconds  float64   `json:"cpuSeconds"`
					MemoryBytes uint64    `json:"memoryBytes"`
					MemoryLimit uint64    `json:"memoryLimit"`
					Pids        uint64    `json:"pids"`
					Time        time.Time `json:"time"`
				} `json:"stats"`
			}
			if err := c.Do(cmd.Context(), "GET", "/pods/"+args[0]+"/stats", nil, &a); err != nil {
				return err
			}
			if !a.Running {
				return output(a, func() { fmt.Println("not running") })
			}
			time.Sleep(time.Second)
			if err := c.Do(cmd.Context(), "GET", "/pods/"+args[0]+"/stats", nil, &b); err != nil {
				return err
			}
			cpu := (b.Stats.CPUSeconds - a.Stats.CPUSeconds) / b.Stats.Time.Sub(a.Stats.Time).Seconds() * 100
			out := map[string]any{"cpuPercent": cpu, "memoryBytes": b.Stats.MemoryBytes, "memoryLimit": b.Stats.MemoryLimit, "pids": b.Stats.Pids}
			return outputCustom(out, func() {
				fmt.Printf("CPU %.1f%%  memory %s", cpu, humanBytes(b.Stats.MemoryBytes))
				if b.Stats.MemoryLimit > 0 && b.Stats.MemoryLimit < 1<<60 {
					fmt.Printf(" / %s", humanBytes(b.Stats.MemoryLimit))
				}
				fmt.Printf("  processes %d\n", b.Stats.Pids)
			})
		},
	}
}

func podsWait() *cobra.Command {
	var timeout time.Duration
	cmd := &cobra.Command{
		Use: "wait <pod>", Short: "Wait until a pod is running (prints progress)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			deadline := time.Now().Add(timeout)
			last := ""
			for {
				var res struct {
					Pod podView `json:"pod"`
				}
				if err := c.Do(cmd.Context(), "GET", "/pods/"+args[0], nil, &res); err != nil {
					return err
				}
				s := res.Pod.Status.Phase + " " + res.Pod.Status.Message
				if s != last && !flagJSON {
					fmt.Fprintf(os.Stderr, "%s %s\n", time.Now().Format("15:04:05"), strings.TrimSpace(s))
					last = s
				}
				switch res.Pod.Status.Phase {
				case "running":
					return output(res, func() { fmt.Printf("%s is running (ip %s)\n", args[0], res.Pod.Status.IP) })
				case "exited":
					return fmt.Errorf("%s exited: %s", args[0], res.Pod.Status.Message)
				}
				if time.Now().After(deadline) {
					return fmt.Errorf("timed out; last status: %s", strings.TrimSpace(s))
				}
				select {
				case <-cmd.Context().Done():
					return cmd.Context().Err()
				case <-time.After(2 * time.Second):
				}
			}
		},
	}
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Minute, "how long to wait")
	return cmd
}

func humanBytes(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}

// parseUlimit reads "nofile=1024:2048", "nofile=4096" or "memlock=unlimited".
func parseUlimit(s string) (name string, soft, hard int64, err error) {
	name, val, ok := strings.Cut(strings.TrimSpace(s), "=")
	if !ok {
		return "", 0, 0, fmt.Errorf("--ulimit %q: use NAME=SOFT[:HARD]", s)
	}
	parse := func(v string) (int64, error) {
		if v == "unlimited" || v == "-1" {
			return -1, nil
		}
		return strconv.ParseInt(v, 10, 64)
	}
	softS, hardS, two := strings.Cut(val, ":")
	if soft, err = parse(softS); err != nil {
		return "", 0, 0, fmt.Errorf("--ulimit %q: %v", s, err)
	}
	hard = soft
	if two {
		if hard, err = parse(hardS); err != nil {
			return "", 0, 0, fmt.Errorf("--ulimit %q: %v", s, err)
		}
	}
	return name, soft, hard, nil
}
