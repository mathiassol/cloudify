package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

// notifyMineCmd is `cloudify notify mine`: each person's own channels.
func notifyMineCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "mine", Short: "Your own notification channels: alerts about what you can see, sent only to you"}
	list := func(cmd *cobra.Command) ([]notifyChannel, []string, error) {
		c, err := client()
		if err != nil {
			return nil, nil, err
		}
		var res struct {
			Channels []notifyChannel `json:"channels"`
			Types    []string        `json:"types"`
		}
		err = c.Do(cmd.Context(), "GET", "/my/notifications", nil, &res)
		return res.Channels, res.Types, err
	}
	find := func(cmd *cobra.Command, ref string) (string, error) {
		chans, _, err := list(cmd)
		if err != nil {
			return "", err
		}
		for _, ch := range chans {
			if ch.ID == ref || strings.EqualFold(ch.Name, ref) {
				return ch.ID, nil
			}
		}
		return "", fmt.Errorf("no channel %q (see: cloudify notify mine ls)", ref)
	}
	cmd.AddCommand(&cobra.Command{
		Use: "ls", Short: "List your channels",
		RunE: func(cmd *cobra.Command, args []string) error {
			chans, types, err := list(cmd)
			if err != nil {
				return err
			}
			return output(chans, func() {
				if len(chans) == 0 {
					fmt.Printf("No personal channels yet. Add one with: cloudify notify mine add <%s>\n", strings.Join(types, "|"))
					return
				}
				w := table("ID", "NAME", "TYPE", "TARGET", "SENDS", "STATUS")
				for _, ch := range chans {
					sends := "everything you can see"
					if len(ch.Categories) > 0 {
						sends = strings.Join(ch.Categories, ",")
					}
					status := "ok"
					switch {
					case !ch.Enabled:
						status = "paused"
					case ch.LastError != "":
						status = "failing: " + truncate(ch.LastError, 50)
					case ch.LastSentAt.IsZero():
						status = "nothing sent yet"
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s ≥%s\t%s\n", ch.ID, ch.Name, ch.Type, ch.Target, sends, ch.MinSeverity, status)
				}
				w.Flush()
			})
		},
	})
	var name, url, token, chatID, to, minSev string
	var categories, projects, podsF []string
	add := &cobra.Command{
		Use:   "add <email|telegram|ntfy|discord|slack|webhook>",
		Short: "Add a channel for yourself (sends a test first)",
		Example: `  cloudify notify mine add email --to me@example.com --projects shop
  cloudify notify mine add ntfy --url https://ntfy.sh/my-secret-topic --min critical
  cloudify notify mine add telegram --token 123:ABC --chat-id 42 --pods web,api`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			body := map[string]any{
				"type": args[0], "name": name, "minSeverity": minSev, "categories": categories, "projects": projects, "pods": podsF,
				"settings": map[string]string{"chatId": chatID, "to": to},
				"secrets":  map[string]string{"url": url, "token": token},
			}
			var res struct {
				Channel notifyChannel `json:"channel"`
			}
			if err := c.Do(cmd.Context(), "POST", "/my/notifications", body, &res); err != nil {
				return err
			}
			if err := c.Do(cmd.Context(), "POST", "/my/notifications/"+res.Channel.ID+"/test", nil, nil); err != nil {
				_ = c.Do(cmd.Context(), "DELETE", "/my/notifications/"+res.Channel.ID, nil, nil)
				return fmt.Errorf("test message failed, channel not added: %w", err)
			}
			return output(res, func() { fmt.Printf("Added %s (%s). A test message was sent.\n", res.Channel.Name, res.Channel.ID) })
		},
	}
	f := add.Flags()
	f.StringVar(&name, "name", "", "channel name")
	f.StringVar(&to, "to", "", "your email address (email)")
	f.StringVar(&url, "url", "", "https URL (ntfy topic, Discord, Slack or webhook)")
	f.StringVar(&token, "token", "", "Telegram bot token or ntfy access token")
	f.StringVar(&chatID, "chat-id", "", "Telegram chat id")
	f.StringVar(&minSev, "min", "warning", "minimum importance: info | warning | critical")
	f.StringSliceVar(&categories, "categories", nil, "only these: pods,endpoints,servers,disk,backups,updates,security")
	f.StringSliceVar(&projects, "projects", nil, "only alerts about pods in these projects")
	f.StringSliceVar(&podsF, "pods", nil, "only alerts about these pods")
	cmd.AddCommand(add)
	cmd.AddCommand(&cobra.Command{
		Use: "test <channel>", Short: "Send yourself a test message", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := find(cmd, args[0])
			if err != nil {
				return err
			}
			c, _ := client()
			if err := c.Do(cmd.Context(), "POST", "/my/notifications/"+id+"/test", nil, nil); err != nil {
				return err
			}
			fmt.Println("Sent.")
			return nil
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use: "rm <channel>", Short: "Delete one of your channels", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := find(cmd, args[0])
			if err != nil {
				return err
			}
			c, _ := client()
			return c.Do(cmd.Context(), "DELETE", "/my/notifications/"+id, nil, nil)
		},
	})
	return cmd
}
