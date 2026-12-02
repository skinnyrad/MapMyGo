package cli

import (
	"errors"
	"flag"
	"fmt"

	"mapmygo/internal/add"
	"mapmygo/internal/inputs"
)

var oceanScopeChoices = []choice{
	{"Regional: full detail in the target's area, coarse zooms worldwide", add.OceanRegional},
	{"Target's area only", add.OceanBounded},
	{"Full detail worldwide (very large)", add.OceanWorldwide},
}

func runAdd(args []string) error {
	fs := flag.NewFlagSet("add", flag.ContinueOnError)
	cf := addConfigFlags(fs, true)
	onConflict := fs.String("on-conflict", "", "merge, replace, or skip (default: merge)")
	workers := fs.Int("workers", 0, "worker threads (0 = one per CPU)")
	batch := fs.Int("batch-size", 0, "tiles per database transaction")
	minZoom := fs.Int("min-zoom", 0, "lowest zoom level to generate (default: the target's)")
	maxZoom := fs.Int("max-zoom", 0, "highest zoom level to generate (default: the target's)")
	oceanArea := fs.String("ocean-area", "", "with only ocean polygons: regional (default; every zoom inside the target's bounds, coarse zooms worldwide), bounded (only inside the target's bounds), or worldwide (full detail at every zoom everywhere; very large)")
	oceanZoom := fs.Int("ocean-world-zoom", add.DefaultOceanWorldZoom, "with --ocean-area regional: the highest zoom at which the ocean is added outside the target's bounds")
	tempDir := fs.String("temp-dir", "", "directory for temporary files (default: the system temp directory if the files fit there, else the target's directory)")
	keepTemp := fs.Bool("leave-temp-files", false, "do not delete the temporary files when the run ends")
	ignoreLimit := fs.Bool("ignore-storage-limit", false, "run even if the disk space estimate says there is not enough")
	setUsage(fs, "Usage: mapmygo add [flags] target.mbtiles source.osm.pbf [water.shp ...]", "Add flags:", "on-conflict", "workers", "batch-size", "min-zoom", "max-zoom", "ocean-area", "ocean-world-zoom", "temp-dir", "leave-temp-files", "ignore-storage-limit")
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
	hasPBF := false
	for _, s := range sources {
		k, err := inputs.Detect(s)
		if err != nil {
			return err
		}
		if k != inputs.PBF && k != inputs.Shapefile {
			return fmt.Errorf("add takes OSM PBF files and ocean polygons; %s is %s", s, k)
		}
		hasPBF = hasPBF || k == inputs.PBF
	}

	cfg, err := cf.config()
	if err != nil {
		return err
	}
	set := setFlags(fs)
	// New tiles cover the target's zoom range unless a config file says otherwise.
	if *cf.use == "" && *cf.load == "" {
		lo, hi, ok, err := add.TargetZoomRange(target)
		if err != nil {
			return err
		}
		if ok {
			cfg.MinZoom, cfg.MaxZoom = lo, hi
		}
	}
	if set["min-zoom"] {
		cfg.MinZoom = *minZoom
	}
	if set["max-zoom"] {
		cfg.MaxZoom = *maxZoom
	}
	if set["temp-dir"] {
		cfg.TempDir = *tempDir
	}
	oceanScope := add.OceanRegional
	if set["ocean-area"] {
		switch *oceanArea {
		case add.OceanRegional, add.OceanBounded, add.OceanWorldwide:
			oceanScope = *oceanArea
		default:
			return fmt.Errorf("--ocean-area must be regional, bounded or worldwide, not %q", *oceanArea)
		}
	}
	oceanWorldZoom := *oceanZoom
	if oceanWorldZoom < 0 || oceanWorldZoom > 30 {
		return fmt.Errorf("--ocean-world-zoom must be between 0 and 30, not %d", oceanWorldZoom)
	}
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
		if !hasPBF {
			extra = append(extra,
				choiceField("Ocean polygons cover", &oceanScope, oceanScopeChoices),
				presetField("Ocean zoom outside target", &oceanWorldZoom, zoomPresets(0, 14)))
		}
		ok, err := runMenu("Add to MBTiles", &cfg, nil, extra, "min_zoom", "max_zoom", "on_conflict", "workers", "batch_size")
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
	return add.Run(add.Options{
		Target:             target,
		Inputs:             sources,
		Config:             cfg,
		OceanScope:         oceanScope,
		OceanWorldZoom:     oceanWorldZoom,
		KeepTemp:           *keepTemp,
		IgnoreStorageLimit: *ignoreLimit,
	})
}
