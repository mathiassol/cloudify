package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type keyView struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Type        string `json:"type"`
	Fingerprint string `json:"fingerprint"`
	Installed   int    `json:"installed"`
	LastLogin   *struct {
		Time time.Time `json:"time"`
		From string    `json:"from"`
	} `json:"lastLogin"`
}

func keysCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "keys", Aliases: []string{"ssh-keys"}, Short: "Your SSH keys and who can log in to your servers"}
	ls := &cobra.Command{
		Use: "ls", Short: "List your SSH keys",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Keys        []keyView `json:"keys"`
				ServerLogin bool      `json:"serverLogin"`
				Account     string    `json:"account"`
				Servers     int       `json:"servers"`
			}
			if err := c.Do(cmd.Context(), "GET", "/ssh/keys", nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				w := table("ID", "NAME", "TYPE", "FINGERPRINT", "SERVERS", "LAST LOGIN")
				for _, k := range res.Keys {
					servers := "-"
					if res.ServerLogin {
						servers = fmt.Sprintf("%d/%d", k.Installed, res.Servers)
					}
					last := "never"
					if k.LastLogin != nil {
						last = k.LastLogin.Time.Local().Format("2006-01-02 15:04") + " from " + k.LastLogin.From
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", k.ID, k.Name, strings.TrimPrefix(k.Type, "ssh-"), k.Fingerprint, servers, last)
				}
				w.Flush()
				if res.ServerLogin {
					fmt.Printf("\nThese keys can log in as %s on every server (ssh %s@<server>).\n", res.Account, res.Account)
				} else {
					fmt.Println("\nYou don't have the Server login permission: keys are not installed on servers.")
				}
			})
		},
	}
	var name string
	add := &cobra.Command{
		Use:   "add [public-key-file]",
		Short: "Add a public key (default: ~/.ssh/id_ed25519.pub; - reads stdin)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path := ""
			if len(args) == 1 {
				path = args[0]
			} else if home, err := os.UserHomeDir(); err == nil {
				for _, f := range []string{"id_ed25519.pub", "id_ecdsa.pub", "id_rsa.pub"} {
					if _, err := os.Stat(filepath.Join(home, ".ssh", f)); err == nil {
						path = filepath.Join(home, ".ssh", f)
						break
					}
				}
			}
			if path == "" {
				return fmt.Errorf("no public key found in ~/.ssh; create one with: ssh-keygen -t ed25519")
			}
			var b []byte
			var err error
			if path == "-" {
				b, err = io.ReadAll(io.LimitReader(os.Stdin, 64<<10))
			} else {
				b, err = os.ReadFile(path)
			}
			if err != nil {
				return err
			}
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Key keyView `json:"key"`
			}
			if err := c.Do(cmd.Context(), "POST", "/ssh/keys", map[string]any{"name": name, "publicKey": string(b)}, &res); err != nil {
				return err
			}
			return output(res, func() { fmt.Printf("Added %s (%s)\n", res.Key.Name, res.Key.Fingerprint) })
		},
	}
	add.Flags().StringVar(&name, "name", "", "name for the key (default: its comment)")
	rm := &cobra.Command{
		Use: "rm <id>", Short: "Remove one of your keys (also from every server)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			return c.Do(cmd.Context(), "DELETE", "/ssh/keys/"+args[0], nil, nil)
		},
	}
	imp := &cobra.Command{
		Use: "import <github-user>", Short: "Import the public keys on a GitHub profile", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Added   []keyView `json:"added"`
				Skipped int       `json:"skipped"`
			}
			if err := c.Do(cmd.Context(), "POST", "/ssh/keys/github", map[string]any{"username": args[0]}, &res); err != nil {
				return err
			}
			return output(res, func() { fmt.Printf("Imported %d key(s), %d already added.\n", len(res.Added), res.Skipped) })
		},
	}
	servers := &cobra.Command{
		Use: "servers", Short: "Every key on every server, password login and recent logins",
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var res struct {
				Servers []struct {
					Name string `json:"name"`
					SSHD struct {
						Installed     bool   `json:"installed"`
						Port          string `json:"port"`
						PasswordLogin bool   `json:"passwordLogin"`
					} `json:"sshd"`
					Failed24h    int `json:"failed24h"`
					FailedIPs24h int `json:"failedIps24h"`
				} `json:"servers"`
				Keys []struct {
					Fingerprint string `json:"fingerprint"`
					Comment     string `json:"comment"`
					Owner       string `json:"owner"`
					Managed     bool   `json:"managed"`
					Places      []struct {
						NodeName string `json:"nodeName"`
						Account  string `json:"account"`
					} `json:"places"`
				} `json:"keys"`
			}
			if err := c.Do(cmd.Context(), "GET", "/ssh/servers", nil, &res); err != nil {
				return err
			}
			return output(res, func() {
				w := table("SERVER", "PORT", "PASSWORD LOGIN", "FAILED (24H)")
				for _, s := range res.Servers {
					pw := "off"
					if s.SSHD.PasswordLogin {
						pw = "ON"
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%d from %d IPs\n", s.Name, s.SSHD.Port, pw, s.Failed24h, s.FailedIPs24h)
				}
				w.Flush()
				fmt.Println()
				w = table("KEY", "BELONGS TO", "CAN LOG IN AS", "FINGERPRINT")
				for _, k := range res.Keys {
					owner := k.Owner
					if owner == "" {
						owner = "UNKNOWN"
					}
					var where []string
					for _, p := range k.Places {
						where = append(where, p.Account+"@"+p.NodeName)
					}
					label := k.Comment
					if label == "" {
						label = "(no comment)"
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", label, owner, strings.Join(where, ","), k.Fingerprint)
				}
				w.Flush()
			})
		},
	}
	cmd.AddCommand(ls, add, rm, imp, servers)
	return cmd
}
