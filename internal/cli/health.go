package cli

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type podHealth struct {
	Status   string    `json:"status"`
	Message  string    `json:"message"`
	Since    time.Time `json:"since"`
	Restarts int       `json:"restarts"`
}

// parseHealth turns "http:8080/healthz", "tcp:25565", "cmd:pg_isready" or
// "off" into a health check spec.
func parseHealth(s string) (map[string]any, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "off" || s == "none" {
		return map[string]any{"type": ""}, nil
	}
	kind, rest, ok := strings.Cut(s, ":")
	if !ok {
		return nil, fmt.Errorf("health check %q: use http:PORT/PATH, tcp:PORT or cmd:COMMAND", s)
	}
	switch strings.ToLower(kind) {
	case "http":
		port, path, _ := strings.Cut(rest, "/")
		n, err := strconv.Atoi(port)
		if err != nil {
			return nil, fmt.Errorf("health check: bad port %q", port)
		}
		return map[string]any{"type": "http", "port": n, "path": "/" + path}, nil
	case "tcp":
		n, err := strconv.Atoi(rest)
		if err != nil {
			return nil, fmt.Errorf("health check: bad port %q", rest)
		}
		return map[string]any{"type": "tcp", "port": n}, nil
	case "cmd", "command", "exec":
		return map[string]any{"type": "command", "command": rest}, nil
	}
	return nil, fmt.Errorf("health check type %q: use http, tcp or cmd", kind)
}

func healthLabel(h *podHealth) string {
	if h == nil {
		return ""
	}
	return h.Status
}

func podsHealthCmd() *cobra.Command {
	var interval, timeout, failures, grace int
	var noRestart bool
	cmd := &cobra.Command{
		Use:   "health <pod> [http:PORT/PATH | tcp:PORT | cmd:COMMAND | off]",
		Short: "Show or set a pod's health check (restarts the pod when it stops answering)",
		Args:  cobra.RangeArgs(1, 2),
		Example: `  cloudify pods health web                         # show the check and its state
  cloudify pods health web http:8080/healthz
  cloudify pods health mc tcp:25565 --grace 300     # slow to start
  cloudify pods health db 'cmd:pg_isready -U postgres'
  cloudify pods health web off`,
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
			if len(args) == 1 {
				return outputCustom(map[string]any{"healthCheck": cur.Pod["healthCheck"], "health": cur.Pod["health"]}, func() {
					hc, _ := cur.Pod["healthCheck"].(map[string]any)
					if hc == nil {
						fmt.Println("No health check. Add one, e.g.: cloudify pods health " + args[0] + " http:8080/healthz")
						return
					}
					desc := fmt.Sprint(hc["type"])
					switch hc["type"] {
					case "http":
						desc = fmt.Sprintf("HTTP :%v%v", hc["port"], hc["path"])
					case "tcp":
						desc = fmt.Sprintf("TCP :%v", hc["port"])
					case "command":
						desc = fmt.Sprintf("command: %v", hc["command"])
					}
					restart := "restarts the pod when unhealthy"
					if r, ok := hc["restart"].(bool); ok && !r {
						restart = "does not restart the pod"
					}
					fmt.Printf("Check:  %s every %vs (timeout %vs), unhealthy after %v failures, %vs grace after start; %s\n",
						desc, hc["intervalSeconds"], hc["timeoutSeconds"], hc["failures"], hc["graceSeconds"], restart)
					if h, ok := cur.Pod["health"].(map[string]any); ok {
						since, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(h["since"]))
						fmt.Printf("State:  %v since %s", h["status"], ago(since))
						if r, ok := h["restarts"].(float64); ok && r > 0 {
							fmt.Printf(", restarted %d times by the check", int(r))
						}
						fmt.Println()
						if m, ok := h["message"].(string); ok && m != "" {
							fmt.Println("        " + m)
						}
					} else {
						fmt.Println("State:  not checked yet")
					}
				})
			}
			hc, err := parseHealth(args[1])
			if err != nil {
				return err
			}
			if hc["type"] != "" {
				for flag, kv := range map[string]struct {
					key string
					v   int
				}{"interval": {"intervalSeconds", interval}, "timeout": {"timeoutSeconds", timeout}, "failures": {"failures", failures}, "grace": {"graceSeconds", grace}} {
					if cmd.Flags().Changed(flag) {
						hc[kv.key] = kv.v
					}
				}
				if noRestart {
					hc["restart"] = false
				}
			}
			spec := map[string]any{}
			for _, k := range specKeys {
				if v, ok := cur.Pod[k]; ok && v != nil {
					spec[k] = v
				}
			}
			spec["healthCheck"] = hc
			var res struct {
				Pod map[string]any `json:"pod"`
			}
			if err := c.Do(cmd.Context(), "PATCH", "/pods/"+args[0], spec, &res); err != nil {
				return err
			}
			return outputCustom(res.Pod["healthCheck"], func() {
				if hc["type"] == "" {
					fmt.Println("Health check removed.")
					return
				}
				fmt.Println("Health check saved. The pod keeps running; checks start after the grace period.")
			})
		},
	}
	f := cmd.Flags()
	f.IntVar(&interval, "interval", 0, "seconds between checks (default 15)")
	f.IntVar(&timeout, "timeout", 0, "seconds to wait for an answer (default 5)")
	f.IntVar(&failures, "failures", 0, "failed checks in a row before the pod is unhealthy (default 3)")
	f.IntVar(&grace, "grace", 0, "seconds after a start before failures count (default 60)")
	f.BoolVar(&noRestart, "no-restart", false, "only report, do not restart the pod")
	return cmd
}
