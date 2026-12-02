package cli

import (
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type fileEntry struct {
	Name    string    `json:"name"`
	Path    string    `json:"path"`
	Dir     bool      `json:"dir"`
	Size    int64     `json:"size"`
	Mode    string    `json:"mode"`
	ModTime time.Time `json:"modTime"`
}

// remote parses "pod:/path".
func remote(s string) (pod, p string, ok bool) {
	i := strings.Index(s, ":")
	if i <= 0 || (len(s) > 1 && s[1] == ':' && len(s) > 2 && (s[2] == '\\' || s[2] == '/')) { // C:\ windows paths
		return "", "", false
	}
	pod, p = s[:i], s[i+1:]
	if p == "" {
		p = "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return pod, p, true
}

func q(p string) string { return url.QueryEscape(p) }

func listRemote(cmd *cobra.Command, c *Client, pod, p string) ([]fileEntry, bool, error) {
	var res struct {
		Entries     []fileEntry `json:"entries"`
		VolumesOnly bool        `json:"volumesOnly"`
	}
	err := c.Do(cmd.Context(), "GET", "/pods/"+pod+"/files?path="+q(p), nil, &res)
	return res.Entries, res.VolumesOnly, err
}

func upload(cmd *cobra.Command, c *Client, pod, local, dst string) (int, error) {
	st, err := os.Stat(local)
	if err != nil {
		return 0, err
	}
	if !st.IsDir() {
		f, err := os.Open(local)
		if err != nil {
			return 0, err
		}
		defer f.Close()
		resp, err := c.Raw(cmd.Context(), "PUT", "/pods/"+pod+"/files/content?path="+q(dst), f)
		if err != nil {
			return 0, fmt.Errorf("upload %s: %w", local, err)
		}
		resp.Body.Close()
		return 1, nil
	}
	n := 0
	err = filepath.WalkDir(local, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(local, p)
		k, err := upload(cmd, c, pod, p, path.Join(dst, filepath.ToSlash(rel)))
		n += k
		return err
	})
	return n, err
}

func download(cmd *cobra.Command, c *Client, pod, src, local string) (int, error) {
	entries, _, err := listRemote(cmd, c, pod, src)
	if err == nil {
		// src is a directory
		if err := os.MkdirAll(local, 0o755); err != nil {
			return 0, err
		}
		n := 0
		for _, e := range entries {
			k, err := download(cmd, c, pod, e.Path, filepath.Join(local, e.Name))
			n += k
			if err != nil {
				return n, err
			}
		}
		return n, nil
	}
	resp, err := c.Raw(cmd.Context(), "GET", "/pods/"+pod+"/files/content?path="+q(src), nil)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if st, err := os.Stat(local); err == nil && st.IsDir() {
		local = filepath.Join(local, path.Base(src))
	}
	f, err := os.Create(local)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	_, err = io.Copy(f, resp.Body)
	return 1, err
}

func cpCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "cp <src> <dst>",
		Short: "Copy files/folders between this computer and a pod (pod:/path)",
		Example: `  cloudify cp ./mods/create.jar mc:/data/mods/
  cloudify cp ./site web:/usr/share/nginx/html
  cloudify cp mc:/data/world ./backup/world`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			sp, spath, sRemote := remote(args[0])
			dp, dpath, dRemote := remote(args[1])
			var n int
			switch {
			case !sRemote && dRemote:
				if strings.HasSuffix(dpath, "/") {
					dpath = path.Join(dpath, filepath.Base(args[0]))
				}
				n, err = upload(cmd, c, dp, args[0], dpath)
			case sRemote && !dRemote:
				n, err = download(cmd, c, sp, spath, args[1])
			default:
				return fmt.Errorf("exactly one side must be pod:/path")
			}
			if err != nil {
				return err
			}
			return outputCustom(map[string]int{"files": n}, func() { fmt.Printf("Copied %d file(s)\n", n) })
		},
	}
}

func filesCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "files", Aliases: []string{"fs"}, Short: "Browse and edit pod files"}
	cmd.AddCommand(&cobra.Command{
		Use: "ls <pod>:<path>", Short: "List a directory", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			pod, p, ok := remote(args[0])
			if !ok {
				pod, p = args[0], "/"
			}
			c, err := client()
			if err != nil {
				return err
			}
			entries, volOnly, err := listRemote(cmd, c, pod, p)
			if err != nil {
				return err
			}
			return outputCustom(map[string]any{"path": p, "entries": entries, "volumesOnly": volOnly}, func() {
				if volOnly {
					fmt.Fprintln(os.Stderr, "(pod not running: showing persistent volumes only)")
				}
				w := table("MODE", "SIZE", "MODIFIED", "NAME")
				for _, e := range entries {
					name := e.Name
					if e.Dir {
						name += "/"
					}
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", e.Mode, humanBytes(uint64(e.Size)), e.ModTime.Local().Format("2006-01-02 15:04"), name)
				}
				w.Flush()
			})
		},
	}, &cobra.Command{
		Use: "cat <pod>:<path>", Short: "Print a file", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			pod, p, ok := remote(args[0])
			if !ok {
				return fmt.Errorf("use pod:/path")
			}
			c, err := client()
			if err != nil {
				return err
			}
			resp, err := c.Raw(cmd.Context(), "GET", "/pods/"+pod+"/files/content?path="+q(p), nil)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			_, err = io.Copy(os.Stdout, resp.Body)
			return err
		},
	}, &cobra.Command{
		Use: "write <pod>:<path>", Short: "Write stdin to a file", Args: cobra.ExactArgs(1),
		Example: "  echo 'motd=Hello' | cloudify files write mc:/data/server.properties",
		RunE: func(cmd *cobra.Command, args []string) error {
			pod, p, ok := remote(args[0])
			if !ok {
				return fmt.Errorf("use pod:/path")
			}
			c, err := client()
			if err != nil {
				return err
			}
			resp, err := c.Raw(cmd.Context(), "PUT", "/pods/"+pod+"/files/content?path="+q(p), os.Stdin)
			if err != nil {
				return err
			}
			resp.Body.Close()
			return nil
		},
	}, &cobra.Command{
		Use: "rm <pod>:<path>", Short: "Delete a file or folder (recursive)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			pod, p, ok := remote(args[0])
			if !ok {
				return fmt.Errorf("use pod:/path")
			}
			c, err := client()
			if err != nil {
				return err
			}
			return c.Do(cmd.Context(), "DELETE", "/pods/"+pod+"/files?path="+q(p), nil, nil)
		},
	}, &cobra.Command{
		Use: "mkdir <pod>:<path>", Short: "Create a directory", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			pod, p, ok := remote(args[0])
			if !ok {
				return fmt.Errorf("use pod:/path")
			}
			c, err := client()
			if err != nil {
				return err
			}
			return c.Do(cmd.Context(), "POST", "/pods/"+pod+"/files/mkdir", map[string]string{"path": p}, nil)
		},
	}, &cobra.Command{
		Use: "mv <pod>:<from> <to>", Short: "Move/rename a file", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			pod, from, ok := remote(args[0])
			if !ok {
				return fmt.Errorf("use pod:/path")
			}
			to := args[1]
			if _, p, ok := remote(to); ok {
				to = p
			}
			c, err := client()
			if err != nil {
				return err
			}
			return c.Do(cmd.Context(), "POST", "/pods/"+pod+"/files/rename", map[string]string{"from": from, "to": to}, nil)
		},
	})
	return cmd
}
