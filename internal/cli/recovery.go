package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

func sysRecoveryFile() *cobra.Command {
	var out, passFile string
	cmd := &cobra.Command{
		Use:   "recovery-file",
		Short: "Download an encrypted recovery file (owner only): rebuilds the cluster if every server is lost",
		Long: `The recovery file holds the cluster's keys, users, settings, pods and backup
plans, encrypted with a passphrase you choose. Keep it outside Cloudify. To
rebuild the cluster on a fresh server:

  cloudifyd setup --restore cloudify-recovery.cfy

Pod data comes back from off-site backups (cloudify backups restore <pod>).
Cloudify also stores a copy at every backup destination once a day, which
"cloudifyd recover" can use instead.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			var pass string
			if passFile != "" {
				b, err := os.ReadFile(passFile)
				if err != nil {
					return err
				}
				pass = strings.TrimRight(string(b), "\r\n")
			} else {
				if !term.IsTerminal(int(os.Stdin.Fd())) {
					return errors.New("use --passphrase-file when not running in a terminal")
				}
				fmt.Fprint(os.Stderr, "Passphrase for the recovery file (12+ characters): ")
				a, err := term.ReadPassword(int(os.Stdin.Fd()))
				fmt.Fprintln(os.Stderr)
				if err != nil {
					return err
				}
				fmt.Fprint(os.Stderr, "Again: ")
				b, err := term.ReadPassword(int(os.Stdin.Fd()))
				fmt.Fprintln(os.Stderr)
				if err != nil {
					return err
				}
				if string(a) != string(b) {
					return errors.New("the passphrases do not match")
				}
				pass = string(a)
			}
			if out == "" {
				out = "cloudify-recovery-" + time.Now().Format("2006-01-02") + ".cfy"
			}
			body, _ := json.Marshal(map[string]string{"passphrase": pass})
			resp, err := c.req(cmd.Context(), "POST", "/recovery/file", bytes.NewReader(body), "application/json")
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			f, err := os.OpenFile(out, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
			if err != nil {
				return err
			}
			n, err := io.Copy(f, resp.Body)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				os.Remove(out)
				return err
			}
			fmt.Printf("Saved %s (%d KB). Keep it and the passphrase somewhere safe, outside this cluster.\n", out, n/1024)
			fmt.Println("Rebuild with: cloudifyd setup --restore " + out)
			return nil
		},
	}
	cmd.Flags().StringVarP(&out, "output", "o", "", "file to write (default cloudify-recovery-<date>.cfy)")
	cmd.Flags().StringVar(&passFile, "passphrase-file", "", "read the passphrase from a file")
	return cmd
}
