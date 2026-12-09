package cli

import (
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type notifyChannel struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Type        string    `json:"type"`
	Target      string    `json:"target"`
	Categories  []string  `json:"categories"`
	MinSeverity string    `json:"minSeverity"`
	Enabled     bool      `json:"enabled"`
	LastError   string    `json:"lastError"`
	LastSentAt  time.Time `json:"lastSentAt"`
}

type notifyEntry struct {
	Time       time.Time `json:"time"`
	Kind       string    `json:"kind"`
	Severity   string    `json:"severity"`
	Title      string    `json:"title"`
	Resolved   bool      `json:"resolved"`
	Node       string    `json:"node"`
	Deliveries []struct {
		Name string `json:"name"`
		OK   bool   `json:"ok"`
	} `json:"deliveries"`
}

func notifyCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "notify", Aliases: []string{"notifications"}, Short: "Notification channels: Discord, Slack, Telegram, ntfy, webhooks, email"}
	overview := func(cmd *cobra.Command) ([]notifyChannel, []notifyEntry, error) {
		c, err := client()
		if err != nil {
			return nil, nil, err
		}
		var res struct {
			Channels []notifyChannel `json:"channels"`
			History  []notifyEntry   `json:"history"`
		}
		err = c.Do(cmd.Context(), "GET", "/notifications", nil, &res)
		return res.Channels, res.History, err
	}
	find := func(cmd *cobra.Command, ref string) (string, error) {
		chans, _, err := overview(cmd)
		if err != nil {
			return "", err
		}
		for _, ch := range chans {
			if ch.ID == ref || strings.EqualFold(ch.Name, ref) {
				return ch.ID, nil
			}
		}
		return "", fmt.Errorf("no channel %q (see: cloudify notify ls)", ref)
	}
	ls := &cobra.Command{
		Use: "ls", Short: "List channels",
		RunE: func(cmd *cobra.Command, args []string) error {
			chans, _, err := overview(cmd)
			if err != nil {
				return err
			}
			return output(chans, func() {
				w := table("ID", "NAME", "TYPE", "TARGET", "SENDS", "STATUS")
				for _, ch := range chans {
					sends := "everything"
					if len(ch.Categories) > 0 {
						sends = strings.Join(ch.Categories, ",")
					}
					sends += " ≥" + ch.MinSeverity
					status := "ok"
					switch {
					case !ch.Enabled:
						status = "paused"
					case ch.LastError != "":
						status = "failing: " + truncate(ch.LastError, 50)
					case ch.LastSentAt.IsZero():
						status = "nothing sent yet"
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", ch.ID, ch.Name, ch.Type, ch.Target, sends, status)
				}
				w.Flush()
			})
		},
	}
	var name, url, token, chatID, signing, smtpHost, smtpPort, smtpUser, smtpPass, smtpTLS, from, to, minSev, quiet, quietTZ string
	var categories []string
	var noRecoveries, relay bool
	add := &cobra.Command{
		Use:   "add <discord|slack|telegram|ntfy|webhook|email>",
		Short: "Add a channel (sends a test first)",
		Example: `  cloudify notify add discord --url https://discord.com/api/webhooks/…
  cloudify notify add ntfy --url https://ntfy.sh/my-secret-topic --min critical
  cloudify notify add telegram --token 123:ABC --chat-id 42 --categories pods,servers
  cloudify notify add email --smtp-host smtp.example.com --smtp-user me --smtp-password … --from cloudify@example.com --to me@example.com`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			body := map[string]any{
				"type": args[0], "name": name, "minSeverity": minSev, "recoveries": !noRecoveries, "categories": categories, "mailRelay": relay,
				"settings": map[string]string{"chatId": chatID, "smtpHost": smtpHost, "smtpPort": smtpPort, "smtpUser": smtpUser, "smtpTls": smtpTLS, "from": from, "to": to},
				"secrets":  map[string]string{"url": url, "token": token, "password": smtpPass, "signing": signing},
			}
			if quiet != "" {
				start, end, ok := strings.Cut(quiet, "-")
				if !ok {
					return fmt.Errorf("--quiet takes HH:MM-HH:MM, e.g. 22:00-07:00")
				}
				body["quiet"] = map[string]string{"start": start, "end": end, "timeZone": quietTZ}
			}
			if err := c.Do(cmd.Context(), "POST", "/notifications/test", body, nil); err != nil {
				return fmt.Errorf("test message failed, channel not added: %w", err)
			}
			var res struct {
				Channel notifyChannel `json:"channel"`
			}
			if err := c.Do(cmd.Context(), "POST", "/notifications/channels", body, &res); err != nil {
				return err
			}
			return output(res, func() { fmt.Printf("Added %s (%s). A test message was sent.\n", res.Channel.Name, res.Channel.ID) })
		},
	}
	f := add.Flags()
	f.StringVar(&name, "name", "", "channel name")
	f.StringVar(&url, "url", "", "webhook / topic URL (discord, slack, ntfy, webhook)")
	f.StringVar(&token, "token", "", "Telegram bot token or ntfy access token")
	f.StringVar(&chatID, "chat-id", "", "Telegram chat id")
	f.StringVar(&signing, "signing-secret", "", "webhook HMAC signing secret")
	f.StringVar(&smtpHost, "smtp-host", "", "SMTP server")
	f.StringVar(&smtpPort, "smtp-port", "", "SMTP port (default 587, 465 for --smtp-tls tls)")
	f.StringVar(&smtpUser, "smtp-user", "", "SMTP username")
	f.StringVar(&smtpPass, "smtp-password", "", "SMTP password")
	f.StringVar(&smtpTLS, "smtp-tls", "starttls", "starttls | tls | none")
	f.StringVar(&from, "from", "", "sender address")
	f.StringVar(&to, "to", "", "recipients, comma separated")
	f.StringVar(&minSev, "min", "warning", "minimum importance: info | warning | critical")
	f.StringSliceVar(&categories, "categories", nil, "only these: pods,endpoints,servers,disk,backups,updates,security (default: everything)")
	f.BoolVar(&noRecoveries, "no-recoveries", false, "do not send 'back to normal' messages")
	f.StringVar(&quiet, "quiet", "", "quiet hours, e.g. 22:00-07:00: only critical alerts are sent then")
	f.StringVar(&quietTZ, "tz", "UTC", "time zone for --quiet, e.g. Europe/Oslo")
	f.BoolVar(&relay, "personal-relay", false, "email: also send people's personal email notifications through this SMTP server")

	test := &cobra.Command{
		Use: "test <channel>", Short: "Send a test message", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := find(cmd, args[0])
			if err != nil {
				return err
			}
			c, _ := client()
			if err := c.Do(cmd.Context(), "POST", "/notifications/channels/"+id+"/test", nil, nil); err != nil {
				return err
			}
			fmt.Println("Test sent.")
			return nil
		},
	}
	rm := &cobra.Command{
		Use: "rm <channel>", Short: "Delete a channel", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := find(cmd, args[0])
			if err != nil {
				return err
			}
			c, _ := client()
			return c.Do(cmd.Context(), "DELETE", "/notifications/channels/"+id, nil, nil)
		},
	}
	history := &cobra.Command{
		Use: "history", Short: "Recent notifications from every server",
		RunE: func(cmd *cobra.Command, args []string) error {
			_, hist, err := overview(cmd)
			if err != nil {
				return err
			}
			return output(hist, func() {
				w := table("WHEN", "LEVEL", "TITLE", "FROM", "SENT TO")
				for _, e := range hist {
					lvl := e.Severity
					if e.Resolved {
						lvl = "resolved"
					}
					var to []string
					for _, d := range e.Deliveries {
						s := d.Name
						if !d.OK {
							s += " (failed)"
						}
						to = append(to, s)
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", e.Time.Local().Format("01-02 15:04"), lvl, truncate(e.Title, 60), e.Node, strings.Join(to, ", "))
				}
				w.Flush()
			})
		},
	}
	cmd.AddCommand(ls, add, test, rm, history, notifyMineCmd())
	return cmd
}
