package cli

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"golang.org/x/term"

	"mapmygo/internal/config"
)

const usageText = `Usage: mapmygo <command> [flags] [files...]

Commands:
  create       Build a new MBTiles file from OSM PBF files (and optional ocean polygons)
               mapmygo create [--output f] a.osm.pbf [b.osm.pbf ...] [water.shp]
  add          Add data from PBF files or ocean polygons to an existing MBTiles file
               mapmygo add target.mbtiles source.osm.pbf [water.shp ...]
  modify       Remove features from an MBTiles file by rule
               mapmygo modify target.mbtiles
  config init  Write the default configuration to a YAML file
  serve        Serve tiles from an MBTiles or PMTiles file over HTTP
               mapmygo serve [flags] tiles.mbtiles   (or just: mapmygo tiles.mbtiles)

Input files are recognised by their contents, not their names.
Add -i to create, add, or modify to open the interactive menu.`

// Run executes the command named by args[0].
func Run(args []string) error {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, usageText)
		return errors.New("no command given")
	}
	switch args[0] {
	case "serve":
		return runServe(args[1:])
	case "config":
		return runConfig(args[1:])
	case "modify":
		return runModify(args[1:])
	case "create":
		return runCreate(args[1:])
	case "add":
		return runAdd(args[1:])
	case "help", "-h", "--help":
		fmt.Println(usageText)
		return nil
	}
	if _, err := os.Stat(args[0]); err == nil {
		return runServe(args)
	}
	if strings.HasSuffix(args[0], ".mbtiles") || strings.HasSuffix(args[0], ".pmtiles") {
		return fmt.Errorf("file not found: %s", args[0])
	}
	return fmt.Errorf("unknown command %q (run mapmygo help)", args[0])
}

// parseArgs parses flags that may appear before, between, or after the
// positional file arguments, and returns the positional arguments in order.
func parseArgs(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return positional, nil
		}
		positional = append(positional, rest[0])
		args = rest[1:]
	}
}

// loadConfig returns the configuration from path, or the defaults when path is empty.
func loadConfig(path string) (config.Config, error) {
	if path == "" {
		return config.Default(), nil
	}
	return config.Load(path)
}

// setFlags reports which flags were given on the command line.
func setFlags(fs *flag.FlagSet) map[string]bool {
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	return set
}

// isInteractive reports whether the menu should open: either -i was given, or
// no config file was given and stdin is a terminal.
func isInteractive(forced bool, configPath string) bool {
	if forced {
		return true
	}
	return configPath == "" && term.IsTerminal(int(os.Stdin.Fd()))
}

func runConfig(args []string) error {
	if len(args) < 1 || args[0] != "init" {
		return errors.New("usage: mapmygo config init [--out mapmygo.yaml]")
	}
	fs := flag.NewFlagSet("config init", flag.ContinueOnError)
	out := fs.String("out", "mapmygo.yaml", "file to write")
	if _, err := parseArgs(fs, args[1:]); err != nil {
		return err
	}
	if _, err := os.Stat(*out); err == nil {
		return fmt.Errorf("%s already exists; choose another --out", *out)
	}
	if err := config.Save(*out, config.Default()); err != nil {
		return err
	}
	fmt.Println("wrote", *out)
	return nil
}
