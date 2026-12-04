package cli

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type imageUpdate struct {
	At         time.Time `json:"at"`
	Trigger    string    `json:"trigger"`
	From       string    `json:"from"`
	To         string    `json:"to"`
	OK         bool      `json:"ok"`
	RolledBack bool      `json:"rolledBack"`
	Message    string    `json:"message"`
}

type imageView struct {
	Pod        string       `json:"pod"`
	Image      string       `json:"image"`
	Current    string       `json:"current"`
	Latest     string       `json:"latest"`
	Available  bool         `json:"available"`
	CheckedAt  time.Time    `json:"checkedAt"`
	Error      string       `json:"error"`
	Updating   bool         `json:"updating"`
	Step       string       `json:"step"`
	Previous   string       `json:"previous"`
	LastUpdate *imageUpdate `json:"lastUpdate"`
	Checkable  bool         `json:"checkable"`
	Policy     struct {
		Mode   string `json:"mode"`
		Window string `json:"window"`
	} `json:"policy"`
}

func shortDigest(d string) string {
	d = strings.TrimPrefix(d, "sha256:")
	if len(d) > 12 {
		return d[:12]
	}
	return d
}

func (v imageView) state() string {
	switch {
	case !v.Checkable:
		return "not checked (VM or pinned digest)"
	case v.Policy.Mode == "off":
		return "checks off"
	case v.Updating:
		return "updating: " + v.Step
	case v.Error != "":
		return "error: " + truncate(v.Error, 60)
	case v.CheckedAt.IsZero():
		return "not checked yet"
	case v.Available:
		return "UPDATE AVAILABLE"
	}
	return "up to date"
}

func getImage(cmd *cobra.Command, pod string) (imageView, error) {
	c, err := client()
	if err != nil {
		return imageView{}, err
	}
	var res struct {
		Image imageView `json:"image"`
	}
	err = c.Do(cmd.Context(), "GET", "/images/"+url.PathEscape(pod), nil, &res)
	return res.Image, err
}

func imagesCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "images", Aliases: []string{"image"}, Short: "Image updates: see which pods have a newer image, update them, set automatic updates"}
	var onlyUpdates bool
	ls := &cobra.Command{
		Use: "ls", Short: "Show each pod's image and whether a newer one is available",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Images []imageView `json:"images"`
			}
			if err := c.Do(cmd.Context(), "GET", "/images", nil, &res); err != nil {
				return err
			}
			if onlyUpdates {
				keep := res.Images[:0]
				for _, v := range res.Images {
					if v.Available {
						keep = append(keep, v)
					}
				}
				res.Images = keep
			}
			return output(res, func() {
				if len(res.Images) == 0 {
					fmt.Println("Nothing to show.")
					return
				}
				w := table("POD", "IMAGE", "STATE", "POLICY", "CHECKED")
				for _, v := range res.Images {
					pol := v.Policy.Mode
					if pol == "auto" && v.Policy.Window != "" {
						pol += " (" + v.Policy.Window + ")"
					}
					checked := "-"
					if !v.CheckedAt.IsZero() {
						checked = ago(v.CheckedAt) + " ago"
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", v.Pod, truncate(v.Image, 40), v.state(), pol, checked)
				}
				w.Flush()
			})
		},
	}
	ls.Flags().BoolVar(&onlyUpdates, "updates", false, "only pods with a newer image")
	cmd.AddCommand(ls)

	cmd.AddCommand(&cobra.Command{
		Use: "check <pod>", Short: "Ask the registry now whether a newer image exists", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Image imageView `json:"image"`
			}
			if err := c.Do(cmd.Context(), "POST", "/images/"+url.PathEscape(args[0])+"/check", nil, &res); err != nil {
				return err
			}
			v := res.Image
			return output(v, func() {
				fmt.Printf("%s (%s): %s\n", v.Pod, v.Image, v.state())
				if v.Current != "" {
					fmt.Printf("  running %s", shortDigest(v.Current))
					if v.Available {
						fmt.Printf(", registry has %s. Update with: cloudify images update %s", shortDigest(v.Latest), v.Pod)
					}
					fmt.Println()
				}
			})
		},
	})

	var wait time.Duration
	update := &cobra.Command{
		Use: "update <pod>", Short: "Update a pod to its newest image (snapshot first, roll back if it does not come up)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			before, err := getImage(cmd, args[0])
			if err != nil {
				return err
			}
			if !confirm(fmt.Sprintf("Update %s (%s)? It restarts; a snapshot is taken first and the update is rolled back if the pod does not come up.", args[0], before.Image)) {
				return fmt.Errorf("cancelled (use -y to confirm)")
			}
			if err := c.Do(cmd.Context(), "POST", "/images/"+url.PathEscape(args[0])+"/update", nil, nil); err != nil {
				return err
			}
			deadline, step := time.Now().Add(wait), ""
			var v imageView
			for time.Now().Before(deadline) {
				time.Sleep(2 * time.Second)
				if v, err = getImage(cmd, args[0]); err != nil {
					continue
				}
				if v.Updating && v.Step != step {
					step = v.Step
					fmt.Println("  " + map[string]string{"snapshot": "taking a snapshot", "pull": "pulling the new image", "restart": "restarting",
						"verify": "waiting for the pod to run and pass its health check", "rollback": "rolling back"}[step])
				}
				if !v.Updating && v.LastUpdate != nil && (before.LastUpdate == nil || !v.LastUpdate.At.Equal(before.LastUpdate.At)) {
					break
				}
			}
			if v.Updating || v.LastUpdate == nil {
				return fmt.Errorf("still updating after %s; follow with: cloudify images ls", wait)
			}
			if !v.LastUpdate.OK {
				return fmt.Errorf("%s", v.LastUpdate.Message)
			}
			fmt.Printf("%s: %s\n", args[0], v.LastUpdate.Message)
			return nil
		},
	}
	update.Flags().DurationVar(&wait, "wait", 15*time.Minute, "how long to wait for the result")
	cmd.AddCommand(update)

	cmd.AddCommand(&cobra.Command{
		Use: "rollback <pod>", Short: "Switch a pod back to the image it ran before its last update (data unchanged)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			if !confirm(fmt.Sprintf("Switch %s back to its previous image? It restarts.", args[0])) {
				return fmt.Errorf("cancelled (use -y to confirm)")
			}
			var res struct {
				Update imageUpdate `json:"update"`
			}
			if err := c.Do(cmd.Context(), "POST", "/images/"+url.PathEscape(args[0])+"/rollback", nil, &res); err != nil {
				return err
			}
			fmt.Printf("%s: %s\n", args[0], res.Update.Message)
			return nil
		},
	})

	var auto, notify, off bool
	var window string
	policy := &cobra.Command{
		Use: "policy <pod>", Short: "Choose what happens when a newer image appears: notify (default), auto or off", Args: cobra.ExactArgs(1),
		Example: `  cloudify images policy web --auto --window "0 4 * * *"   # update automatically, at 04:00
  cloudify images policy db --notify                          # only tell me
  cloudify images policy legacy --off                         # do not check`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			mode, n := "", 0
			for m, set := range map[string]bool{"auto": auto, "notify": notify, "off": off} {
				if set {
					mode, n = m, n+1
				}
			}
			if n != 1 {
				return fmt.Errorf("choose one of --auto, --notify or --off")
			}
			if window != "" && mode != "auto" {
				return fmt.Errorf("--window only applies with --auto")
			}
			var res struct {
				Image imageView `json:"image"`
			}
			if err := c.Do(cmd.Context(), "PUT", "/images/"+url.PathEscape(args[0])+"/policy", map[string]string{"mode": mode, "window": window}, &res); err != nil {
				return err
			}
			msg := map[string]string{"auto": "updates automatically", "notify": "tells you about new images", "off": "is not checked for new images"}[mode]
			if mode == "auto" && window != "" {
				msg += " (starting at " + window + ")"
			}
			fmt.Printf("%s %s.\n", args[0], msg)
			return nil
		},
	}
	policy.Flags().BoolVar(&auto, "auto", false, "update automatically (snapshot first, roll back on failure)")
	policy.Flags().BoolVar(&notify, "notify", false, "only notify about new images")
	policy.Flags().BoolVar(&off, "off", false, "do not check this pod's image")
	policy.Flags().StringVar(&window, "window", "", `when automatic updates may start (cron), e.g. "0 4 * * *"; default any time`)
	cmd.AddCommand(policy)
	return cmd
}
