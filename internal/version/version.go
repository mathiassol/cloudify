// Package version holds build metadata injected via -ldflags.
package version

var (
	Version = "dev"
	Commit  = "none"
	// TestFault is only set (via -ldflags) for update-system tests:
	// "crash" makes the daemon exit at start, "unhealthy" fails health checks.
	TestFault = ""
)
