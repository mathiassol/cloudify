package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type backupDest struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	Location  string `json:"location"`
	Ready     bool   `json:"ready"`
	PublicKey string `json:"publicKey"`
	Pods      int    `json:"pods"`
	Status    struct {
		CheckedAt time.Time `json:"checkedAt"`
		Error     string    `json:"error"`
		Size      int64     `json:"size"`
	} `json:"status"`
}

type backupRun struct {
	ID         string    `json:"id"`
	Kind       string    `json:"kind"`
	Pod        string    `json:"pod"`
	Status     string    `json:"status"`
	Message    string    `json:"message"`
	Error      string    `json:"error"`
	StartedAt  time.Time `json:"startedAt"`
	FinishedAt time.Time `json:"finishedAt"`
	Snapshot   string    `json:"snapshot"`
	Files      int       `json:"files"`
	Bytes      int64     `json:"bytes"`
	Added      int64     `json:"added"`
	App        string    `json:"app"`
	Target     string    `json:"target"`
	Trigger    string    `json:"trigger"`
}

type backupPlan struct {
	Pod         string `json:"pod"`
	Destination string `json:"destination"`
	Enabled     bool   `json:"enabled"`
	EveryHours  int    `json:"everyHours"`
	Hour        int    `json:"hour"`
	Retention   struct {
		Last    int `json:"last"`
		Daily   int `json:"daily"`
		Weekly  int `json:"weekly"`
		Monthly int `json:"monthly"`
	} `json:"retention"`
	Mode        string     `json:"mode"`
	Dumps       string     `json:"dumps"`
	PreHook     string     `json:"preHook"`
	PostHook    string     `json:"postHook"`
	Verify      bool       `json:"verify"`
	PointInTime bool       `json:"pointInTime"`
	WindowDays  int        `json:"windowDays"`
	PodExists   bool       `json:"podExists"`
	App         string     `json:"app"`
	LastRun     *backupRun `json:"lastRun"`
	LastOK      *backupRun `json:"lastOk"`
	LastVerify  *backupRun `json:"lastVerify"`
	NextAt      time.Time  `json:"nextAt"`
}

type backupSnapshot struct {
	ID      string    `json:"id"`
	ShortID string    `json:"shortId"`
	Time    time.Time `json:"time"`
	Pod     string    `json:"pod"`
	Size    int64     `json:"size"`
	Files   int       `json:"files"`
	Added   int64     `json:"added"`
}

func schedule(p backupPlan) string {
	if !p.Enabled {
		return "paused"
	}
	switch {
	case p.EveryHours == 168:
		return fmt.Sprintf("weekly %02d:00 UTC", p.Hour)
	case p.EveryHours == 24:
		return fmt.Sprintf("daily %02d:00 UTC", p.Hour)
	case p.EveryHours == 1:
		return "hourly"
	}
	return fmt.Sprintf("every %dh", p.EveryHours)
}

func runSummary(r *backupRun) string {
	if r == nil {
		return "never"
	}
	switch r.Status {
	case "running":
		return "running: " + r.Message
	case "failed":
		return "failed " + ago(r.StartedAt) + ": " + r.Error
	}
	s := "ok " + ago(r.FinishedAt)
	if r.Kind == "backup" {
		s += fmt.Sprintf(", %s (+%s)", humanBytes(uint64(r.Bytes)), humanBytes(uint64(r.Added)))
	}
	return s
}

func backupsCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "backups", Aliases: []string{"backup"}, Short: "Off-site backups: destinations, per-pod plans, restores"}
	overview := func(ctx context.Context) ([]backupDest, []backupPlan, []backupRun, error) {
		c, err := client()
		if err != nil {
			return nil, nil, nil, err
		}
		var res struct {
			Destinations []backupDest `json:"destinations"`
			Plans        []backupPlan `json:"plans"`
			Runs         []backupRun  `json:"runs"`
		}
		err = c.Do(ctx, "GET", "/backups", nil, &res)
		return res.Destinations, res.Plans, res.Runs, err
	}
	findDest := func(ctx context.Context, ref string) (backupDest, error) {
		dests, _, _, err := overview(ctx)
		if err != nil {
			return backupDest{}, err
		}
		for _, d := range dests {
			if d.ID == ref || strings.EqualFold(d.Name, ref) {
				return d, nil
			}
		}
		if ref == "" && len(dests) == 1 {
			return dests[0], nil
		}
		return backupDest{}, fmt.Errorf("no destination %q (see: cloudify backups destinations)", ref)
	}

	cmd.AddCommand(&cobra.Command{
		Use: "ls", Short: "Backup plans and their latest results",
		RunE: func(cmd *cobra.Command, args []string) error {
			dests, plans, _, err := overview(cmd.Context())
			if err != nil {
				return err
			}
			names := map[string]string{}
			for _, d := range dests {
				names[d.ID] = d.Name
			}
			return output(plans, func() {
				if len(dests) == 0 {
					fmt.Println("No backup destinations yet. Add one with: cloudify backups destinations add --help")
					return
				}
				if len(plans) == 0 {
					fmt.Println("No pod has a backup plan. Add one with: cloudify backups enable <pod> --to <destination>")
					return
				}
				w := table("POD", "TO", "SCHEDULE", "LAST BACKUP", "NEXT", "VERIFIED")
				for _, p := range plans {
					next := "-"
					if p.Enabled && !p.NextAt.IsZero() {
						next = p.NextAt.Local().Format("01-02 15:04")
					}
					ver := "-"
					if p.LastVerify != nil {
						ver = p.LastVerify.Status + " " + ago(p.LastVerify.StartedAt)
					}
					pod := p.Pod
					if !p.PodExists {
						pod += " (deleted)"
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", pod, names[p.Destination], schedule(p), runSummary(p.LastRun), next, ver)
				}
				w.Flush()
			})
		},
	})

	dest := &cobra.Command{Use: "destinations", Aliases: []string{"dest", "destination"}, Short: "Where backups are stored"}
	dest.AddCommand(&cobra.Command{
		Use: "ls", Short: "List destinations",
		RunE: func(cmd *cobra.Command, args []string) error {
			dests, _, _, err := overview(cmd.Context())
			if err != nil {
				return err
			}
			return output(dests, func() {
				w := table("NAME", "TYPE", "LOCATION", "PODS", "STORED", "STATUS")
				for _, d := range dests {
					st := "ok"
					switch {
					case !d.Ready:
						st = "not connected: " + d.Status.Error
					case d.Status.Error != "":
						st = "error: " + d.Status.Error
					}
					size := "-"
					if d.Status.Size > 0 {
						size = humanBytes(uint64(d.Status.Size))
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%s\t%s\n", d.Name, d.Type, d.Location, d.Pods, size, st)
				}
				w.Flush()
			})
		},
	})
	var in struct {
		Type, Endpoint, Bucket, Region, AccessKey, SecretKey, Host, User, Path, Password string
		Port                                                                             int
	}
	add := &cobra.Command{
		Use:   "add <name>",
		Short: "Add a destination (S3-compatible storage, SFTP or a local folder)",
		Args:  cobra.ExactArgs(1),
		Example: `  cloudify backups destinations add b2 --type s3 --endpoint https://s3.eu-central-003.backblazeb2.com --bucket my-backups --access-key KEY --secret-key -
  cloudify backups destinations add r2 --type s3 --endpoint https://<account>.r2.cloudflarestorage.com --bucket cloudify --access-key KEY --secret-key -
  cloudify backups destinations add box --type sftp --host u123.your-storagebox.de --port 23 --user u123
  cloudify backups destinations add nas --type local --path /mnt/nas/cloudify
  # Reconnect to existing backups (e.g. after rebuilding the cluster):
  cloudify backups destinations add b2 --type s3 ... --recovery-key -`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			rd := bufio.NewReader(os.Stdin)
			readStdin := func(v *string, what string) {
				if *v == "-" {
					fmt.Fprintf(os.Stderr, "%s: ", what)
					s, _ := rd.ReadString('\n')
					*v = strings.TrimSpace(s)
				}
			}
			readStdin(&in.SecretKey, "Secret key")
			readStdin(&in.Password, "Recovery key")
			body := map[string]any{"name": args[0], "type": in.Type, "endpoint": in.Endpoint, "bucket": in.Bucket, "region": in.Region,
				"accessKey": in.AccessKey, "secretKey": in.SecretKey, "host": in.Host, "port": in.Port, "user": in.User, "path": in.Path, "password": in.Password}
			var res struct {
				Destination backupDest `json:"destination"`
				Ready       bool       `json:"ready"`
				Error       string     `json:"error"`
			}
			if err := c.Do(cmd.Context(), "POST", "/backups/destinations", body, &res); err != nil {
				return err
			}
			return output(res, func() {
				d := res.Destination
				if res.Ready {
					fmt.Printf("Connected to %s (%s).\n\n", d.Name, d.Location)
					fmt.Println("Save the recovery key somewhere outside Cloudify: cloudify backups destinations key " + d.Name)
					return
				}
				fmt.Printf("Saved %s, but it is not connected yet: %s\n\n", d.Name, res.Error)
				if d.PublicKey != "" {
					fmt.Printf("Add this key to the SFTP account's authorized keys:\n\n  %s\n\nThen run: cloudify backups destinations check %s\n", d.PublicKey, d.Name)
				}
			})
		},
	}
	f := add.Flags()
	f.StringVar(&in.Type, "type", "", "s3 | sftp | local")
	f.StringVar(&in.Endpoint, "endpoint", "", "S3 endpoint URL (default AWS)")
	f.StringVar(&in.Bucket, "bucket", "", "S3 bucket")
	f.StringVar(&in.Region, "region", "", "S3 region (if the provider needs one)")
	f.StringVar(&in.AccessKey, "access-key", "", "S3 access key id")
	f.StringVar(&in.SecretKey, "secret-key", "", "S3 secret key (- to type it)")
	f.StringVar(&in.Host, "host", "", "SFTP host")
	f.IntVar(&in.Port, "port", 0, "SFTP port (default 22)")
	f.StringVar(&in.User, "user", "", "SFTP user")
	f.StringVar(&in.Path, "path", "", "folder (S3 prefix, SFTP folder or local folder)")
	f.StringVar(&in.Password, "recovery-key", "", "recovery key of existing backups at this location (- to type it)")
	_ = add.MarkFlagRequired("type")
	dest.AddCommand(add)
	dest.AddCommand(&cobra.Command{
		Use: "check <name>", Short: "Test a destination and verify the stored data", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			d, err := findDest(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			c, _ := client()
			var res struct {
				OK    bool   `json:"ok"`
				Error string `json:"error"`
			}
			fmt.Fprintln(os.Stderr, "Checking "+d.Name+" (this can take a minute)...")
			if err := c.Do(cmd.Context(), "POST", "/backups/destinations/"+d.ID+"/check", nil, &res); err != nil {
				return err
			}
			if !res.OK {
				return fmt.Errorf("%s", res.Error)
			}
			fmt.Println(d.Name + " is connected and its data checks out.")
			return nil
		},
	})
	dest.AddCommand(&cobra.Command{
		Use: "key <name>", Short: "Show the recovery key (needed to reach the backups without this cluster)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			d, err := findDest(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			c, _ := client()
			var res struct {
				RecoveryKey string `json:"recoveryKey"`
				Repository  string `json:"repository"`
				Note        string `json:"note"`
			}
			if err := c.Do(cmd.Context(), "POST", "/backups/destinations/"+d.ID+"/recovery-key", nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				fmt.Printf("Recovery key: %s\nRepository:   %s\n\n%s\n", res.RecoveryKey, res.Repository, res.Note)
			})
		},
	})
	var force bool
	rm := &cobra.Command{
		Use: "rm <name>", Short: "Remove a destination (the stored backups are kept)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			d, err := findDest(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if !confirm(fmt.Sprintf("Remove destination %s? Backups already stored there stay.", d.Name)) {
				return nil
			}
			c, _ := client()
			q := ""
			if force {
				q = "?force=true"
			}
			return c.Do(cmd.Context(), "DELETE", "/backups/destinations/"+d.ID+q, nil, nil)
		},
	}
	rm.Flags().BoolVar(&force, "force", false, "also remove the plans that use it")
	dest.AddCommand(rm)
	cmd.AddCommand(dest)

	// enable / disable
	var to, every, mode, dumps, pre, post string
	var hour, keepLast, keepDaily, keepWeekly, keepMonthly int
	var verify, noVerify, pitr, noPitr bool
	var windowDays int
	enable := &cobra.Command{
		Use: "enable <pod>", Short: "Back up a pod on a schedule (or change its plan)", Args: cobra.ExactArgs(1),
		Example: `  cloudify backups enable db --to b2                     # daily at 03:00 UTC, database dump detected
  cloudify backups enable mc --to box --every 6h --keep-daily 14
  cloudify backups enable app --to b2 --mode stop        # stop the pod briefly for a consistent copy
  cloudify backups enable app --to b2 --pre 'php artisan down' --post 'php artisan up'`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var cur struct {
				Plan *backupPlan `json:"plan"`
				App  *struct {
					Name     string   `json:"name"`
					Dump     bool     `json:"dump"`
					Excluded []string `json:"excluded"`
				} `json:"app"`
			}
			if err := c.Do(cmd.Context(), "GET", "/pods/"+args[0]+"/backup", nil, &cur); err != nil {
				return err
			}
			pl := backupPlan{Enabled: true, Hour: 3, Verify: true}
			if cur.Plan != nil {
				pl = *cur.Plan
				pl.Enabled = true
			}
			if to != "" || pl.Destination == "" {
				d, err := findDest(cmd.Context(), to)
				if err != nil {
					return err
				}
				pl.Destination = d.ID
			}
			fl := cmd.Flags()
			if fl.Changed("every") {
				switch strings.ToLower(every) {
				case "daily", "24h", "1d":
					pl.EveryHours = 24
				case "weekly", "7d", "168h":
					pl.EveryHours = 168
				case "hourly":
					pl.EveryHours = 1
				default:
					d, err := time.ParseDuration(every)
					if err != nil || d < time.Hour || d%time.Hour != 0 {
						return fmt.Errorf("--every takes whole hours (1h-24h), daily or weekly")
					}
					pl.EveryHours = int(d / time.Hour)
				}
			}
			if fl.Changed("hour") {
				pl.Hour = hour
			}
			if fl.Changed("keep-last") {
				pl.Retention.Last = keepLast
			}
			if fl.Changed("keep-daily") {
				pl.Retention.Daily = keepDaily
			}
			if fl.Changed("keep-weekly") {
				pl.Retention.Weekly = keepWeekly
			}
			if fl.Changed("keep-monthly") {
				pl.Retention.Monthly = keepMonthly
			}
			if fl.Changed("mode") {
				pl.Mode = mode
			}
			if fl.Changed("dumps") {
				pl.Dumps = dumps
			}
			if fl.Changed("pre") {
				pl.PreHook = pre
			}
			if fl.Changed("post") {
				pl.PostHook = post
			}
			if verify {
				pl.Verify = true
			}
			if noVerify {
				pl.Verify = false
			}
			if pitr {
				pl.PointInTime = true
			}
			if noPitr {
				pl.PointInTime = false
			}
			if fl.Changed("window-days") {
				pl.WindowDays = windowDays
			}
			var res struct {
				Plan backupPlan `json:"plan"`
			}
			if err := c.Do(cmd.Context(), "PUT", "/pods/"+args[0]+"/backup", map[string]any{
				"destination": pl.Destination, "enabled": pl.Enabled, "everyHours": pl.EveryHours, "hour": pl.Hour,
				"retention": pl.Retention, "mode": pl.Mode, "dumps": pl.Dumps, "preHook": pl.PreHook, "postHook": pl.PostHook, "verify": pl.Verify,
				"pointInTime": pl.PointInTime, "windowDays": pl.WindowDays,
			}, &res); err != nil {
				return err
			}
			return output(res.Plan, func() {
				p := res.Plan
				fmt.Printf("Backing up %s %s, keeping %d latest, %d daily, %d weekly, %d monthly.\n", p.Pod, schedule(p),
					p.Retention.Last, p.Retention.Daily, p.Retention.Weekly, p.Retention.Monthly)
				if p.App != "" {
					fmt.Printf("Detected: %s", p.App)
					if cur.App != nil && len(cur.App.Excluded) > 0 {
						fmt.Printf(" (volume %s is covered by the dump)", strings.Join(cur.App.Excluded, ", "))
					}
					fmt.Println(".")
				}
				if cur.Plan == nil {
					fmt.Println("The first backup starts within a minute. Follow it with: cloudify backups ls")
				}
				if p.PointInTime {
					fmt.Println("Point-in-time restore is on: the database's change log is uploaded every two minutes (the pod may restart once to turn it on).")
				}
			})
		},
	}
	ef := enable.Flags()
	ef.StringVar(&to, "to", "", "destination name")
	ef.StringVar(&every, "every", "daily", "how often: 1h-24h, daily or weekly")
	ef.IntVar(&hour, "hour", 3, "hour of day (UTC) for daily and weekly backups")
	ef.IntVar(&keepLast, "keep-last", 3, "keep the newest N backups")
	ef.IntVar(&keepDaily, "keep-daily", 7, "keep one backup per day for N days")
	ef.IntVar(&keepWeekly, "keep-weekly", 4, "keep one backup per week for N weeks")
	ef.IntVar(&keepMonthly, "keep-monthly", 6, "keep one backup per month for N months")
	ef.StringVar(&mode, "mode", "live", "live (pod keeps running) or stop (stopped during the backup)")
	ef.StringVar(&dumps, "dumps", "auto", "auto (database dumps for known images) or off")
	ef.StringVar(&pre, "pre", "", "command to run in the pod before the backup")
	ef.StringVar(&post, "post", "", "command to run in the pod after the backup")
	ef.BoolVar(&verify, "verify", false, "test-restore the latest backup weekly (default for new plans)")
	ef.BoolVar(&noVerify, "no-verify", false, "do not test-restore weekly")
	ef.BoolVar(&pitr, "point-in-time", false, "keep the database's change log between backups, to restore to any moment (PostgreSQL, MySQL, MariaDB)")
	ef.BoolVar(&noPitr, "no-point-in-time", false, "stop keeping the change log")
	ef.IntVar(&windowDays, "window-days", 0, "how many days back point-in-time restore reaches (default 7)")
	cmd.AddCommand(enable)

	cmd.AddCommand(&cobra.Command{
		Use: "disable <pod>", Short: "Stop backing up a pod (its backups are kept)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			return c.Do(cmd.Context(), "DELETE", "/pods/"+args[0]+"/backup", nil, nil)
		},
	})

	var wait bool
	run := &cobra.Command{
		Use: "run <pod>", Short: "Back up a pod now", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Run backupRun `json:"run"`
			}
			if err := c.Do(cmd.Context(), "POST", "/pods/"+args[0]+"/backup/run", nil, &res); err != nil {
				return err
			}
			if !wait {
				fmt.Println("Backup started. Follow it with: cloudify backups ls")
				return nil
			}
			return waitRun(cmd.Context(), c, res.Run.ID)
		},
	}
	run.Flags().BoolVarP(&wait, "wait", "w", false, "wait until it finishes")
	cmd.AddCommand(run)

	var vWait bool
	verifyCmd := &cobra.Command{
		Use: "verify <pod>", Short: "Test-restore the latest backup into a scratch folder", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Run backupRun `json:"run"`
			}
			if err := c.Do(cmd.Context(), "POST", "/pods/"+args[0]+"/backup/verify", nil, &res); err != nil {
				return err
			}
			if !vWait {
				fmt.Println("Test restore started. Follow it with: cloudify backups history " + args[0])
				return nil
			}
			return waitRun(cmd.Context(), c, res.Run.ID)
		},
	}
	verifyCmd.Flags().BoolVarP(&vWait, "wait", "w", true, "wait until it finishes")
	cmd.AddCommand(verifyCmd)

	var fromDest string
	snaps := &cobra.Command{
		Use: "snapshots [pod]", Aliases: []string{"list"}, Short: "List stored backups (of one pod, or everything at a destination)", Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Snapshots []backupSnapshot `json:"snapshots"`
			}
			switch {
			case len(args) == 1 && fromDest == "":
				err = c.Do(cmd.Context(), "GET", "/pods/"+args[0]+"/backup/snapshots", nil, &res)
			default:
				d, ferr := findDest(cmd.Context(), fromDest)
				if ferr != nil {
					return ferr
				}
				q := ""
				if len(args) == 1 {
					q = "?pod=" + args[0]
				}
				err = c.Do(cmd.Context(), "GET", "/backups/destinations/"+d.ID+"/snapshots"+q, nil, &res)
			}
			if err != nil {
				return err
			}
			return output(res.Snapshots, func() {
				if len(res.Snapshots) == 0 {
					fmt.Println("No backups stored.")
					return
				}
				w := table("ID", "POD", "TIME", "SIZE", "FILES", "NEW DATA")
				for _, s := range res.Snapshots {
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\t%s\n", s.ShortID, s.Pod, s.Time.Local().Format("2006-01-02 15:04"), humanBytes(uint64(s.Size)), s.Files, humanBytes(uint64(s.Added)))
				}
				w.Flush()
			})
		},
	}
	snaps.Flags().StringVar(&fromDest, "from", "", "destination (lists every pod's backups there)")
	cmd.AddCommand(snaps)

	var snapID, as, node, rFrom, toTime string
	var rWait bool
	restore := &cobra.Command{
		Use: "restore <pod>", Short: "Restore a pod from a backup (in place, on another server, or as a new pod)", Args: cobra.ExactArgs(1),
		Example: `  cloudify backups restore db                       # latest backup, in place
  cloudify backups restore db --snapshot 4f2a9c1e --as db-copy
  cloudify backups restore mc --node Netcup#1       # move it to another server
  cloudify backups restore web --from b2            # a pod that no longer exists (e.g. on a new cluster)
  cloudify backups restore db --to-time "10m ago"   # a database as it was ten minutes ago`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			body := map[string]any{"snapshot": snapID, "as": as, "node": node}
			if toTime != "" {
				t, err := parseWhen(toTime)
				if err != nil {
					return err
				}
				body["targetTime"] = t.UTC().Format(time.RFC3339)
			}
			path := "/pods/" + args[0] + "/backup/restore"
			if rFrom != "" {
				d, err := findDest(cmd.Context(), rFrom)
				if err != nil {
					return err
				}
				body["destination"], body["pod"] = d.ID, args[0]
				path = "/backups/restore"
			}
			target := args[0]
			if as != "" {
				target = as
			}
			if as == "" && !confirm(fmt.Sprintf("Replace %s's data with the backup? The pod is stopped while it is restored.", target)) {
				return nil
			}
			var res struct {
				Run backupRun `json:"run"`
			}
			if err := c.Do(cmd.Context(), "POST", path, body, &res); err != nil {
				return err
			}
			if !rWait {
				fmt.Println("Restore started. Follow it with: cloudify backups history " + args[0])
				return nil
			}
			return waitRun(cmd.Context(), c, res.Run.ID)
		},
	}
	rf := restore.Flags()
	rf.StringVar(&snapID, "snapshot", "", "backup id (default: the latest)")
	rf.StringVar(&toTime, "to-time", "", "restore a database to this moment: RFC 3339 (2026-12-07T15:04:00Z), \"15:04\" today, or \"10m ago\" (needs --point-in-time on the plan)")
	rf.StringVar(&as, "as", "", "restore into a new pod with this name")
	rf.StringVar(&node, "node", "", "server to restore onto (default: the pod's server)")
	rf.StringVar(&rFrom, "from", "", "destination to restore from (default: the pod's plan)")
	rf.BoolVarP(&rWait, "wait", "w", true, "wait until it finishes")
	cmd.AddCommand(restore)

	cmd.AddCommand(&cobra.Command{
		Use: "history [pod]", Short: "Recent backups, restores and test restores", Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			_, _, runs, err := overview(cmd.Context())
			if err != nil {
				return err
			}
			if len(args) == 1 {
				var f []backupRun
				for _, r := range runs {
					if r.Pod == args[0] || r.Target == args[0] {
						f = append(f, r)
					}
				}
				runs = f
			}
			return output(runs, func() {
				w := table("WHEN", "POD", "WHAT", "RESULT", "DETAILS")
				for _, r := range runs {
					what := r.Kind
					if r.Kind == "restore" && r.Target != r.Pod {
						what += " → " + r.Target
					}
					det := r.Message
					if r.Status == "failed" {
						det = r.Error
					} else if r.Kind == "backup" && r.Status == "ok" {
						det = fmt.Sprintf("%s, %d files, +%s new", humanBytes(uint64(r.Bytes)), r.Files, humanBytes(uint64(r.Added)))
						if r.App != "" {
							det += ", " + r.App
						}
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", r.StartedAt.Local().Format("01-02 15:04"), r.Pod, what, r.Status, det)
				}
				w.Flush()
			})
		},
	})
	return cmd
}

// waitRun polls a run until it finishes.
func waitRun(ctx context.Context, c *Client, id string) error {
	last := ""
	started := time.Now()
	for {
		var res struct {
			Run backupRun `json:"run"`
		}
		if err := c.Do(ctx, "GET", "/backups/runs/"+id, nil, &res); err != nil {
			// A run on another server takes a moment to reach this one.
			var ae *APIError
			if errors.As(err, &ae) && ae.Status == 404 && time.Since(started) < 30*time.Second {
				time.Sleep(time.Second)
				continue
			}
			return err
		}
		r := res.Run
		if r.Message != last && r.Status == "running" {
			fmt.Fprintln(os.Stderr, "  "+r.Message)
			last = r.Message
		}
		switch r.Status {
		case "ok":
			msg := fmt.Sprintf("Done in %s.", r.FinishedAt.Sub(r.StartedAt).Round(time.Second))
			if r.Kind == "backup" {
				msg = fmt.Sprintf("Backed up %s (%d files, %s new) in %s.", humanBytes(uint64(r.Bytes)), r.Files, humanBytes(uint64(r.Added)), r.FinishedAt.Sub(r.StartedAt).Round(time.Second))
			}
			if r.Message != "" && r.Kind != "backup" {
				msg += " " + r.Message
			} else if r.Message != "" {
				msg += "\nNote: " + r.Message
			}
			fmt.Println(msg)
			return nil
		case "failed":
			return fmt.Errorf("%s failed: %s", r.Kind, r.Error)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// parseWhen reads a moment: RFC 3339, "15:04" (today, local time) or "10m ago".
func parseWhen(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if d, ok := strings.CutSuffix(s, " ago"); ok {
		if dur, err := time.ParseDuration(strings.TrimSpace(d)); err == nil && dur > 0 {
			return time.Now().Add(-dur), nil
		}
	}
	for _, layout := range []string{"15:04", "15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			now := time.Now()
			return time.Date(now.Year(), now.Month(), now.Day(), t.Hour(), t.Minute(), t.Second(), 0, time.Local), nil
		}
	}
	for _, layout := range []string{"2006-01-02 15:04", "2006-01-02 15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("cannot read %q as a time: use 2026-12-07T15:04:00Z, \"15:04\" or \"10m ago\"", s)
}
