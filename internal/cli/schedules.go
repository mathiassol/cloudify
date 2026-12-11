package cli

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type scheduleView struct {
	ID          string     `json:"id"`
	Pod         string     `json:"pod"`
	Name        string     `json:"name"`
	Cron        string     `json:"cron"`
	Action      string     `json:"action"`
	ActionLabel string     `json:"actionLabel"`
	Command     string     `json:"command"`
	Timeout     int        `json:"timeout"`
	Enabled     bool       `json:"enabled"`
	Next        *time.Time `json:"next"`
	Last        *struct {
		At       time.Time `json:"at"`
		OK       bool      `json:"ok"`
		Skipped  bool      `json:"skipped"`
		Message  string    `json:"message"`
		Duration float64   `json:"duration"`
	} `json:"last"`
}

type scheduleRun struct {
	ID         string    `json:"id"`
	Trigger    string    `json:"trigger"`
	StartedAt  time.Time `json:"startedAt"`
	FinishedAt time.Time `json:"finishedAt"`
	Running    bool      `json:"running"`
	OK         bool      `json:"ok"`
	Skipped    bool      `json:"skipped"`
	ExitCode   *int      `json:"exitCode"`
	Output     string    `json:"output"`
	Error      string    `json:"error"`
}

func (r scheduleRun) result() string {
	switch {
	case r.Running:
		return "running"
	case r.Skipped:
		return "skipped"
	case r.OK:
		return "ok"
	}
	return "failed"
}

// findSchedule resolves "<pod>/<name>" or an id.
func findSchedule(cmd *cobra.Command, ref string) (scheduleView, error) {
	c, err := client()
	if err != nil {
		return scheduleView{}, err
	}
	var res struct {
		Schedules []scheduleView `json:"schedules"`
	}
	if err := c.Do(cmd.Context(), "GET", "/schedules", nil, &res); err != nil {
		return scheduleView{}, err
	}
	pod, name, hasPod := strings.Cut(ref, "/")
	for _, s := range res.Schedules {
		if s.ID == ref || (hasPod && s.Pod == pod && s.Name == name) {
			return s, nil
		}
	}
	return scheduleView{}, fmt.Errorf("no scheduled task %q (use <pod>/<name> or the id from cloudify schedules ls)", ref)
}

func schedulesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use: "schedules", Aliases: []string{"schedule", "cron", "tasks"},
		Short: "Scheduled tasks for pods: run a command, restart, snapshot or back up on a cron schedule",
	}
	var pod string
	ls := &cobra.Command{
		Use: "ls", Short: "List scheduled tasks",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Schedules []scheduleView `json:"schedules"`
			}
			path := "/schedules"
			if pod != "" {
				path += "?pod=" + url.QueryEscape(pod)
			}
			if err := c.Do(cmd.Context(), "GET", path, nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				if len(res.Schedules) == 0 {
					fmt.Println(`No scheduled tasks. Add one with: cloudify schedules add <pod> --name nightly-restart --cron "0 4 * * *" --restart`)
					return
				}
				w := table("POD", "NAME", "SCHEDULE", "DOES", "NEXT", "LAST")
				for _, s := range res.Schedules {
					next := "disabled"
					if s.Next != nil {
						next = s.Next.Local().Format("Jan 2 15:04")
					}
					last := "never"
					if s.Last != nil {
						last = ago(s.Last.At) + " "
						switch {
						case s.Last.Skipped:
							last += "skipped"
						case s.Last.OK:
							last += "ok"
						default:
							last += "FAILED"
						}
					}
					does := s.ActionLabel
					if s.Action == "command" {
						does = truncate(s.Command, 40)
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", s.Pod, s.Name, s.Cron, does, next, last)
				}
				w.Flush()
			})
		},
	}
	ls.Flags().StringVar(&pod, "pod", "", "only this pod's tasks")
	cmd.AddCommand(ls)

	var name, spec, command, consoleLine, warn string
	var warnSeconds int
	var timeout time.Duration
	var restart, start, stop, snapshot, backup, disabled bool
	add := &cobra.Command{
		Use:   "add <pod>",
		Short: "Add a scheduled task",
		Args:  cobra.ExactArgs(1),
		Long: `Schedules use cron syntax (minute hour day month weekday), descriptors such as
@hourly, @daily, @weekly and @every 6h, and an optional time zone:
"CRON_TZ=Europe/Oslo 0 4 * * *". Without a time zone they follow the server's clock.`,
		Example: `  cloudify schedules add mc --name save --cron "*/30 * * * *" --command "rcon-cli save-all"
  cloudify schedules add mc --name nightly-restart --cron "CRON_TZ=Europe/Oslo 0 5 * * *" --restart
  cloudify schedules add db --name hourly-snapshot --cron @hourly --snapshot
  cloudify schedules add mc --name restart --cron "0 5 * * *" --restart --warn "say Restarting in 1 minute" --warn-seconds 60
  cloudify schedules add mc --name announce --cron @hourly --console "say Vote for us!"`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			action, n := "", 0
			for a, set := range map[string]bool{"command": command != "", "console": consoleLine != "", "restart": restart, "start": start, "stop": stop, "snapshot": snapshot, "backup": backup} {
				if set {
					action, n = a, n+1
				}
			}
			if n != 1 {
				return fmt.Errorf("choose exactly one of --command, --console, --restart, --start, --stop, --snapshot or --backup")
			}
			if name == "" {
				name = action
			}
			body := map[string]any{"pod": args[0], "name": name, "cron": spec, "action": action, "enabled": !disabled}
			if command != "" {
				body["command"] = command
				body["timeout"] = int(timeout.Seconds())
			}
			if consoleLine != "" {
				body["command"] = consoleLine
			}
			if warn != "" {
				body["warn"], body["warnSeconds"] = warn, warnSeconds
			}
			var res struct {
				Schedule scheduleView `json:"schedule"`
			}
			if err := c.Do(cmd.Context(), "POST", "/schedules", body, &res); err != nil {
				return err
			}
			return output(res, func() {
				s := res.Schedule
				fmt.Printf("Added %s/%s.", s.Pod, s.Name)
				if s.Next != nil {
					fmt.Printf(" Next run: %s.", s.Next.Local().Format("Mon Jan 2 15:04 MST"))
				}
				fmt.Printf("\nRun it now with: cloudify schedules run %s/%s\n", s.Pod, s.Name)
			})
		},
	}
	add.Flags().StringVar(&name, "name", "", "task name (unique per pod)")
	add.Flags().StringVar(&spec, "cron", "", `when to run, e.g. "0 4 * * *", @daily, "@every 6h"`)
	add.Flags().StringVar(&command, "command", "", "shell command to run inside the pod")
	add.Flags().DurationVar(&timeout, "timeout", 0, "stop the command after this long (default 10m, max 24h)")
	add.Flags().StringVar(&consoleLine, "console", "", "type this into the pod's console (game servers)")
	add.Flags().StringVar(&warn, "warn", "", "with --restart or --stop: type this into the console first")
	add.Flags().IntVar(&warnSeconds, "warn-seconds", 60, "how long before the restart or stop to warn")
	add.Flags().BoolVar(&restart, "restart", false, "restart the pod")
	add.Flags().BoolVar(&start, "start", false, "start the pod")
	add.Flags().BoolVar(&stop, "stop", false, "stop the pod")
	add.Flags().BoolVar(&snapshot, "snapshot", false, "take a snapshot of the pod's volumes")
	add.Flags().BoolVar(&backup, "backup", false, "back up the pod off-site (needs a backup plan)")
	add.Flags().BoolVar(&disabled, "disabled", false, "add the task switched off")
	_ = add.MarkFlagRequired("cron")
	cmd.AddCommand(add)

	setEnabled := func(use, short string, on bool) *cobra.Command {
		return &cobra.Command{
			Use: use + " <pod>/<name>", Short: short, Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				s, err := findSchedule(cmd, args[0])
				if err != nil {
					return err
				}
				c, _ := client()
				if err := c.Do(cmd.Context(), "PATCH", "/schedules/"+s.ID, map[string]any{"enabled": on}, nil); err != nil {
					return err
				}
				fmt.Printf("%s/%s is %s.\n", s.Pod, s.Name, map[bool]string{true: "on", false: "off"}[on])
				return nil
			},
		}
	}
	cmd.AddCommand(setEnabled("enable", "Switch a task on", true), setEnabled("disable", "Switch a task off", false))

	cmd.AddCommand(&cobra.Command{
		Use: "rm <pod>/<name>", Short: "Remove a scheduled task", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := findSchedule(cmd, args[0])
			if err != nil {
				return err
			}
			if !confirm(fmt.Sprintf("Remove the scheduled task %s/%s?", s.Pod, s.Name)) {
				return fmt.Errorf("cancelled (use -y to confirm)")
			}
			c, _ := client()
			if err := c.Do(cmd.Context(), "DELETE", "/schedules/"+s.ID, nil, nil); err != nil {
				return err
			}
			fmt.Printf("Removed %s/%s.\n", s.Pod, s.Name)
			return nil
		},
	})

	var wait time.Duration
	run := &cobra.Command{
		Use: "run <pod>/<name>", Short: "Run a task now and show its result", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := findSchedule(cmd, args[0])
			if err != nil {
				return err
			}
			c, _ := client()
			var started struct {
				Run scheduleRun `json:"run"`
			}
			if err := c.Do(cmd.Context(), "POST", "/schedules/"+s.ID+"/run", nil, &started); err != nil {
				return err
			}
			r := started.Run
			deadline := time.Now().Add(wait)
			for r.Running && time.Now().Before(deadline) {
				time.Sleep(time.Second)
				var res struct {
					Runs []scheduleRun `json:"runs"`
				}
				if err := c.Do(cmd.Context(), "GET", "/schedules/"+s.ID+"/runs", nil, &res); err != nil {
					return err
				}
				for _, x := range res.Runs {
					if x.ID == r.ID {
						r = x
					}
				}
			}
			if err := output(r, func() {
				if r.Output != "" {
					fmt.Println(strings.TrimRight(r.Output, "\n"))
				}
				if r.Running {
					fmt.Printf("Still running after %s. Follow with: cloudify schedules history %s/%s\n", wait, s.Pod, s.Name)
				}
			}); err != nil {
				return err
			}
			if !r.Running && !r.OK {
				return fmt.Errorf("%s: %s", r.result(), r.Error)
			}
			return nil
		},
	}
	run.Flags().DurationVar(&wait, "wait", 10*time.Minute, "how long to wait for the result")
	cmd.AddCommand(run)

	cmd.AddCommand(&cobra.Command{
		Use: "history <pod>/<name>", Short: "Show a task's recent runs", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := findSchedule(cmd, args[0])
			if err != nil {
				return err
			}
			c, _ := client()
			var res struct {
				Runs []scheduleRun `json:"runs"`
			}
			if err := c.Do(cmd.Context(), "GET", "/schedules/"+s.ID+"/runs", nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				if len(res.Runs) == 0 {
					fmt.Println("No runs yet.")
					return
				}
				w := table("STARTED", "TRIGGER", "RESULT", "TOOK", "DETAILS")
				for _, r := range res.Runs {
					took := ""
					if !r.FinishedAt.IsZero() {
						took = r.FinishedAt.Sub(r.StartedAt).Round(100 * time.Millisecond).String()
					}
					details := r.Error
					if details == "" {
						details = strings.TrimSpace(r.Output)
					}
					if i := strings.IndexByte(details, '\n'); i >= 0 {
						details = details[:i]
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", r.StartedAt.Local().Format("Jan 2 15:04:05"), r.Trigger, r.result(), took, truncate(details, 60))
				}
				w.Flush()
			})
		},
	})
	return cmd
}
