// Command cloudifyd is the Cloudify node daemon.
package main

import (
	_ "time/tzdata" // time zones for quiet hours, also on minimal systems

	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/mathiassol/cloudify/internal/version"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "pod-init" {
		podInit(os.Args[2:])
		return
	}
	root := &cobra.Command{
		Use:           "cloudifyd",
		Short:         "Cloudify node daemon",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(runCmd(), setupCmd(), joinCmd(), recoverCmd(), versionCmd(), selftestCmd(), updateCmd())
	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func versionCmd() *cobra.Command {
	return &cobra.Command{Use: "version", Short: "Print version", Run: func(*cobra.Command, []string) {
		fmt.Println("cloudifyd", version.Version)
	}}
}
