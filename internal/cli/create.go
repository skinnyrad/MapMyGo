package cli

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strings"

	"mapmygo/internal/config"
	"mapmygo/internal/create"
	"mapmygo/internal/inputs"
)

// readOnlyField shows a value in the menu. Selecting it does nothing.
func readOnlyField(label, value string) field {
	return field{
		label: label,
		show:  func() string { return value },
		edit:  func() error { return nil },
	}
}

// fileNames returns the base names of paths, for display.
func fileNames(paths []string) string {
	names := make([]string, len(paths))
	for i, p := range paths {
		names[i] = filepath.Base(p)
	}
	return strings.Join(names, ", ")
}

func runCreate(args []string) error {
	fs := flag.NewFlagSet("create", flag.ContinueOnError)
	output := fs.String("output", "", "output MBTiles file (default "+config.DefaultOutput+")")
	configPath := fs.String("config", "", "YAML config file with settings (not input files)")
	interactive := fs.Bool("i", false, "open the interactive menu")
	workers := fs.Int("workers", 0, "worker threads (0 = one per CPU)")
	batch := fs.Int("batch-size", 0, "tiles per database transaction")
	minZoom := fs.Int("min-zoom", 0, "lowest zoom level to generate")
	maxZoom := fs.Int("max-zoom", 0, "highest zoom level to generate")
	memoryGB := fs.Int("memory-limit", 0, "memory limit in GB (default 8)")
	tempDir := fs.String("temp-dir", "", "directory for temporary files (default: the system temp directory)")
	cpuProfile := fs.String("cpuprofile", "", "write a CPU profile to this file (for performance work)")
	positional, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(positional) == 0 {
		return errors.New("give at least one input: mapmygo create [flags] a.osm.pbf [more.osm.pbf] [water.shp]")
	}
	if *cpuProfile != "" {
		pf, err := os.Create(*cpuProfile)
		if err != nil {
			return err
		}
		defer pf.Close()
		if err := pprof.StartCPUProfile(pf); err != nil {
			return err
		}
		defer pprof.StopCPUProfile()
	}
	for _, p := range positional {
		k, err := inputs.Detect(p)
		if err != nil {
			return err
		}
		if k != inputs.PBF && k != inputs.Shapefile {
			return fmt.Errorf("create takes OSM PBF files and ocean polygons; %s is %s", p, k)
		}
	}

	cfg, err := loadConfig(*configPath)
	if err != nil {
		return err
	}
	set := setFlags(fs)
	if set["output"] {
		cfg.Output = *output
	}
	if set["workers"] {
		cfg.Workers = *workers
	}
	if set["batch-size"] {
		cfg.BatchSize = *batch
	}
	if set["min-zoom"] {
		cfg.MinZoom = *minZoom
	}
	if set["max-zoom"] {
		cfg.MaxZoom = *maxZoom
	}
	if set["memory-limit"] {
		cfg.MemoryLimitGB = *memoryGB
	}
	if set["temp-dir"] {
		cfg.TempDir = *tempDir
	}

	if isInteractive(*interactive, *configPath) {
		extra := []field{readOnlyField("Input files (from the command line)", fileNames(positional))}
		ok, err := runMenu("Create MBTiles", &cfg, nil, extra,
			"output", "name", "attribution", "min_zoom", "max_zoom", "layers", "workers", "batch_size", "memory_limit")
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
		if err := askSave(cfg); err != nil {
			return err
		}
	}

	if err := cfg.Validate(); err != nil {
		return err
	}
	if cfg.Output == "" {
		cfg.Output = config.DefaultOutput
	}
	if _, err := os.Stat(cfg.Output); err == nil {
		return fmt.Errorf("%s already exists; choose another --output", cfg.Output)
	}
	return create.Run(create.Options{
		Inputs: positional,
		Output: cfg.Output,
		Config: cfg,
	})
}
