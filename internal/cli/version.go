package cli

import (
	"runtime/debug"
)

// Version is the release version. CI overrides it at build time:
//
//	go build -ldflags "-X mapmygo/internal/cli.Version=v0.1.0"
//
// When left empty, the version is the git commit hash embedded by the Go
// toolchain (suffixed with "-dirty" for uncommitted changes).
var Version string

// version returns the version string to display.
func version() string {
	if Version != "" {
		return Version
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	var rev string
	var dirty bool
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if rev == "" {
		return "unknown"
	}
	if len(rev) > 7 {
		rev = rev[:7]
	}
	if dirty {
		rev += "-dirty"
	}
	return rev
}
