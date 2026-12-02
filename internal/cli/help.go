package cli

import (
	"flag"
	"fmt"
	"os"
	"strings"
)

// configFlagNames are the flags added by addConfigFlags, in display order.
var configFlagNames = []string{"config", "default-config", "load-config", "save-config", "generate-config"}

// shorthands maps a long flag name to its one-letter alias.
var shorthands = map[string]string{
	"all":             "a",
	"config":          "c",
	"default-config":  "d",
	"output":          "o",
	"load-config":     "l",
	"save-config":     "s",
	"generate-config": "g",
}

// setUsage makes -h/--help on fs print help in the same style as the main
// help: a Usage line, the command's own flags, the config flags (if the
// command has any), then the generic flags.
func setUsage(fs *flag.FlagSet, usage, title string, own ...string) {
	fs.SetOutput(os.Stdout)
	showVersion := new(bool)
	fs.BoolVar(showVersion, "version", false, "show the version of mapmygo")
	fs.BoolVar(showVersion, "v", false, "show the version of mapmygo")
	fs.Usage = func() {
		var config []string
		for _, n := range configFlagNames {
			if fs.Lookup(n) != nil {
				config = append(config, n)
			}
		}

		// Build every row first so descriptions line up across sections.
		type row struct{ left, desc string }
		build := func(names []string) []row {
			rows := make([]row, 0, len(names))
			for _, n := range names {
				f := fs.Lookup(n)
				if f == nil {
					continue
				}
				typ := "string"
				if _, ok := f.Value.(interface{ IsBoolFlag() bool }); ok {
					typ = ""
				} else if f.DefValue == "0" || strings.Trim(f.DefValue, "0123456789") == "" && f.DefValue != "" {
					typ = "int"
				}
				left := "--" + n
				if short, ok := shorthands[n]; ok {
					left = "-" + short + ", " + left
				}
				if typ != "" {
					left += " " + typ
				}
				desc := f.Usage
				if f.DefValue != "" && f.DefValue != "0" && f.DefValue != "false" && !strings.Contains(desc, "default") {
					desc += " (default " + f.DefValue + ")"
				}
				rows = append(rows, row{left, desc})
			}
			return rows
		}
		sections := []struct {
			title string
			rows  []row
		}{
			{title, build(own)},
			{"Config flags:", build(config)},
			{"Generic flags:", []row{{"-h, --help", "show a help message"}, {"-v, --version", "show the version of mapmygo"}}},
		}
		width := 0
		for _, s := range sections {
			for _, r := range s.rows {
				width = max(width, len(r.left))
			}
		}

		var b strings.Builder
		fmt.Fprintln(&b, usage)
		for _, s := range sections {
			if len(s.rows) == 0 {
				continue
			}
			fmt.Fprintf(&b, "\n%s\n", s.title)
			for _, r := range s.rows {
				fmt.Fprintf(&b, "  %-*s  %s\n", width, r.left, r.desc)
			}
		}
		fmt.Fprint(fs.Output(), b.String())
	}
}
