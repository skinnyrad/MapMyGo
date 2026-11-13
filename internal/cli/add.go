package cli

import (
	"errors"
	"flag"
	"fmt"

	"mapmygo/internal/inputs"
)

func runAdd(args []string) error {
	fs := flag.NewFlagSet("add", flag.ContinueOnError)
	cf := addConfigFlags(fs, true)
	onConflict := fs.String("on-conflict", "", "replace, merge, or skip (default: replace; merge for ocean polygons)")
	workers := fs.Int("workers", 0, "worker threads (0 = one per CPU)")
	batch := fs.Int("batch-size", 0, "tiles per database transaction")
	setUsage(fs, "Usage: mapmygo add [flags] target.mbtiles source.osm.pbf [water.shp ...]", "Add flags:", "on-conflict", "workers", "batch-size")
	positional, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if cf.generating() {
		if len(positional) > 0 {
			return errors.New("--generate-config takes no input files")
		}
		return generateConfig(cf, "Generate config file", "on_conflict", "workers", "batch_size")
	}
	if len(positional) < 2 {
		return errors.New("usage: mapmygo add [flags] target.mbtiles source.osm.pbf [water.shp ...]")
	}
	target, sources := positional[0], positional[1:]

	if _, err := inputs.Require(target, inputs.MBTiles); err != nil {
		return fmt.Errorf("the first file must be an MBTiles file to add to: %w", err)
	}
	for _, s := range sources {
		k, err := inputs.Detect(s)
		if err != nil {
			return err
		}
		if k != inputs.PBF && k != inputs.Shapefile {
			return fmt.Errorf("add takes OSM PBF files and ocean polygons; %s is %s", s, k)
		}
	}

	cfg, err := cf.config()
	if err != nil {
		return err
	}
	set := setFlags(fs)
	if set["on-conflict"] {
		cfg.OnConflict = *onConflict
	}
	if set["workers"] {
		cfg.Workers = *workers
	}
	if set["batch-size"] {
		cfg.BatchSize = *batch
	}

	if cf.menu() {
		extra := []field{
			readOnlyField("Target MBTiles file", target),
			readOnlyField("Sources (from the command line)", fileNames(sources)),
		}
		ok, err := runMenu("Add to MBTiles", &cfg, nil, extra, "on_conflict", "workers", "batch_size")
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
	return errors.New("add is not built yet: it needs the PBF reader and tiling, which come next")
}
