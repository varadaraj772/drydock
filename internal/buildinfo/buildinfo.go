// Package buildinfo exposes build metadata injected at link time.
package buildinfo

import "fmt"

// Set via -ldflags "-X github.com/varadaraj772/drydock/internal/buildinfo.Version=..."
var (
	Version = "dev"
	Commit  = "none"
	Date    = "unknown"
)

// String returns a human readable version line.
func String() string {
	return fmt.Sprintf("drydock %s (commit %s, built %s)", Version, Commit, Date)
}
