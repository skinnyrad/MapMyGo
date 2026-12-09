package cli

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"mapmygo/internal/config"
)

const usageText = `Usage: mapmygo <command> [flags] [files...]

Commands:
  serve           Serve an MBTiles or PMTiles file over HTTP: PNG and vector tiles, plus a map viewer
  create          Build a new MBTiles file from OSM PBF files (and optional ocean polygons)
  add             Add data from PBF files or ocean polygons to an existing MBTiles file
  modify          Remove features from an MBTiles file by rule
  info            Show what is in a file: PBF, ocean polygons, MBTiles, PMTiles, or GeoJSON

Generic flags:
  -h, --help      show a help message
  -v, --version   show the version of mapmygo`

// Run executes the command named by args[0]. Incorrect use prints the help of
// the command and returns an *ExitError; so does Ctrl-C in a menu.
func Run(args []string) error {
	return finish(run(args))
}

func run(args []string) error {
	if len(args) < 1 {
		fmt.Println(usageText)
		return nil
	}
	switch args[0] {
	case "serve":
		return runServe(args[1:])
	case "modify":
		return runModify(args[1:])
	case "create":
		return runCreate(args[1:])
	case "add":
		return runAdd(args[1:])
	case "info":
		return runInfo(args[1:])
	case "version", "-v", "--version":
		fmt.Println("mapmygo", version())
		return nil
	case "help", "-h", "--help":
		fmt.Println(usageText)
		return nil
	}
	if _, err := os.Stat(args[0]); err == nil {
		return runServe(args)
	}
	if strings.HasSuffix(args[0], ".mbtiles") || strings.HasSuffix(args[0], ".pmtiles") {
		return runServe(args) // reports the missing file with serve's help
	}
	return usageErr(nil, "unknown command %q", args[0])
}

// parseArgs parses flags that may appear before, between, or after the
// positional file arguments, and returns the positional arguments in order.
func parseArgs(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, errUsageShown // the flag package has printed the problem and the help
		}
		if f := fs.Lookup("version"); f != nil && f.Value.String() == "true" {
			fmt.Println("mapmygo", version())
			return nil, flag.ErrHelp
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return positional, nil
		}
		positional = append(positional, rest[0])
		args = rest[1:]
	}
}

// configFlags are the config-file flags shared by create, add, and modify.
type configFlags struct {
	fs                        *flag.FlagSet
	use, load, save, generate *string
	defaults                  *bool
}

func addConfigFlags(fs *flag.FlagSet, generate bool) configFlags {
	c := configFlags{
		fs:   fs,
		use:  stringFlag(fs, "config", "c", "run with settings from this YAML file, without opening the menu"),
		load: stringFlag(fs, "load-config", "l", "open the menu with settings loaded from this YAML file"),
		save: stringFlag(fs, "save-config", "s", "save the final settings to this YAML file"),
	}
	c.defaults = new(bool)
	fs.BoolVar(c.defaults, "default-config", false, "run with the default settings, without opening the menu")
	fs.BoolVar(c.defaults, "d", false, "run with the default settings, without opening the menu")
	if generate {
		c.generate = stringFlag(fs, "generate-config", "g", "open the menu and save a config file, without any input files")
	}
	return c
}

// stringFlag registers a string flag under both its long name and a
// one-letter shorthand, sharing one value.
func stringFlag(fs *flag.FlagSet, name, short, usage string) *string {
	p := new(string)
	fs.StringVar(p, name, "", usage)
	fs.StringVar(p, short, "", usage)
	return p
}

// generating reports whether --generate-config was given.
func (c configFlags) generating() bool { return c.generate != nil && *c.generate != "" }

// config returns the starting configuration: from --config or --load-config,
// or the defaults.
func (c configFlags) config() (config.Config, error) {
	if *c.use != "" && *c.load != "" {
		return config.Config{}, usageErr(c.fs, "use --config or --load-config, not both")
	}
	if *c.defaults && (*c.use != "" || *c.load != "" || c.generating()) {
		return config.Config{}, usageErr(c.fs, "--default-config cannot be combined with --config, --load-config, or --generate-config")
	}
	if c.generating() && *c.use != "" {
		return config.Config{}, usageErr(c.fs, "--generate-config cannot be combined with --config")
	}
	switch {
	case *c.use != "":
		return config.Load(*c.use)
	case *c.load != "":
		return config.Load(*c.load)
	}
	return config.Default(), nil
}

// menu reports whether the menu should open: always, except with --config
// or --default-config.
func (c configFlags) menu() bool {
	return *c.use == "" && !*c.defaults
}

// saveTo writes cfg to the --save-config file, if one was given.
func (c configFlags) saveTo(cfg config.Config) error {
	if *c.save == "" {
		return nil
	}
	if err := config.Save(*c.save, cfg); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "saved", *c.save)
	return nil
}

// setFlags reports which flags were given on the command line, counting a
// shorthand (such as -o) as its long name (output).
func setFlags(fs *flag.FlagSet) map[string]bool {
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) {
		set[f.Name] = true
		// Report the long name when a shorthand was used.
		for long, short := range shorthands {
			if f.Name == short {
				set[long] = true
			}
		}
	})
	return set
}
