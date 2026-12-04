package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

// apiCmd calls any API path with the saved login (scripting, debugging).
func apiCmd() *cobra.Command {
	var data string
	cmd := &cobra.Command{
		Use:   "api <method> <path>",
		Short: "Call the Cloudify API directly (prints the JSON response)",
		Example: `  cloudify api GET /metrics/nodes/self?range=1h
  cloudify api POST /pods/web/restart
  cloudify api PATCH /backups/destinations/ID --data '{"clusterState":false}'`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := client()
			if err != nil {
				return err
			}
			method := strings.ToUpper(args[0])
			path := args[1]
			if !strings.HasPrefix(path, "/") {
				path = "/" + path
			}
			path = strings.TrimPrefix(path, "/api/v1")
			var body io.Reader
			if data != "" {
				if data == "-" {
					b, err := io.ReadAll(os.Stdin)
					if err != nil {
						return err
					}
					data = string(b)
				}
				if !json.Valid([]byte(data)) {
					return fmt.Errorf("--data is not valid JSON")
				}
				body = strings.NewReader(data)
			} else if method != "GET" && method != "DELETE" {
				body = strings.NewReader("{}")
			}
			resp, err := c.req(cmd.Context(), method, path, body, "application/json")
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			raw, err := io.ReadAll(resp.Body)
			if err != nil {
				return err
			}
			var pretty bytes.Buffer
			if json.Indent(&pretty, raw, "", "  ") == nil {
				fmt.Println(pretty.String())
			} else {
				os.Stdout.Write(raw)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&data, "data", "d", "", "JSON request body ('-' reads stdin)")
	return cmd
}
