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
	output := stringFlag(fs, "output", "o", "output MBTiles file (default "+config.DefaultOutput+")")
	cf := addConfigFlags(fs, true)
	workers := fs.Int("workers", 0, "worker threads (0 = one per CPU)")
	batch := fs.Int("batch-size", 0, "tiles per database transaction")
	minZoom := fs.Int("min-zoom", 0, "lowest zoom level to generate")
	maxZoom := fs.Int("max-zoom", 0, "highest zoom level to generate")
	memoryGB := fs.Int("memory-limit", 0, "memory limit in GB (default 8)")
	tempDir := fs.String("temp-dir", "", "directory for temporary files (default: the system temp directory if the files fit there, else the output's directory)")
	keepTemp := fs.Bool("leave-temp-files", false, "do not delete the temporary files when the run ends")
	ignoreLimit := fs.Bool("ignore-storage-limit", false, "run even if the disk space estimate says there is not enough")
	cpuProfile := fs.String("cpuprofile", "", "write a CPU profile to this file (for performance work)")
	setUsage(fs, "Usage: mapmygo create [flags] a.osm.pbf [more.osm.pbf] [water.shp]", "Create flags:", "output", "workers", "batch-size", "min-zoom", "max-zoom", "memory-limit", "temp-dir", "leave-temp-files", "ignore-storage-limit", "cpuprofile")
	positional, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if cf.generating() {
		if len(positional) > 0 {
			return errors.New("--generate-config takes no input files")
		}
		return generateConfig(cf, "Generate config file", "output", "name", "attribution", "min_zoom", "max_zoom", "layers", "workers", "batch_size", "memory_limit")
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

	cfg, err := cf.config()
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

	if cf.menu() {
		extra := []field{readOnlyField("Input files (from the command line)", fileNames(positional))}
		ok, err := runMenu("Create MBTiles", &cfg, nil, extra,
			"output", "name", "attribution", "min_zoom", "max_zoom", "layers", "workers", "batch_size", "memory_limit")
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
	}

	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := cf.saveTo(cfg); err != nil {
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

		KeepTemp:           *keepTemp,
		IgnoreStorageLimit: *ignoreLimit,
	})
}

// generateConfig opens the menu with no input files and saves the result to
// the --generate-config file.
func generateConfig(cf configFlags, title string, names ...string) error {
	cfg, err := cf.config()
	if err != nil {
		return err
	}
	ok, err := runMenu(title, &cfg, nil, nil, names...)
	if err != nil || !ok {
		return err
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := config.Save(*cf.generate, cfg); err != nil {
		return err
	}
	fmt.Println("saved", *cf.generate)
	return nil
}
