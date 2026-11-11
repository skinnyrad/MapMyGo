package cli

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"mapmygo/internal/edit"
	"mapmygo/internal/inputs"
	"mapmygo/internal/mbtiles"
	"mapmygo/internal/scan"
)

func runModify(args []string) error {
	fs := flag.NewFlagSet("modify", flag.ContinueOnError)
	configPath := fs.String("config", "", "YAML config file (rules are read from its modify section)")
	interactive := fs.Bool("i", false, "open the interactive menu")
	workers := fs.Int("workers", 0, "worker threads (0 = one per CPU)")
	batch := fs.Int("batch-size", 0, "tiles per database transaction")
	positional, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(positional) != 1 {
		return errors.New("usage: mapmygo modify [flags] target.mbtiles")
	}
	target := positional[0]

	if _, err := inputs.Require(target, inputs.MBTiles); err != nil {
		return fmt.Errorf("modify needs an MBTiles file: %w", err)
	}

	cfg, err := loadConfig(*configPath)
	if err != nil {
		return err
	}
	set := setFlags(fs)
	if set["workers"] {
		cfg.Workers = *workers
	}
	if set["batch-size"] {
		cfg.BatchSize = *batch
	}

	db, err := mbtiles.Open(target)
	if err != nil {
		return err
	}
	defer db.Close()

	if isInteractive(*interactive, *configPath) {
		schema, err := scanFile(db, cfg.Workers)
		if err != nil {
			return err
		}
		extra := []field{readOnlyField("File", target)}
		ok, err := runMenu("Modify MBTiles", &cfg, &schema, extra, "rules", "workers", "batch_size")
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
	rules, err := edit.CompileRules(cfg.Modify)
	if err != nil {
		return err
	}
	if len(rules) == 0 {
		return errors.New("no modify rules: add a modify section to the config, or use -i")
	}

	start := time.Now()
	last := time.Now()
	st, err := edit.Remove(db, rules, edit.Options{
		Workers:   cfg.Workers,
		BatchSize: cfg.BatchSize,
		Progress: func(s edit.Stats) {
			if time.Since(last) < 2*time.Second {
				return
			}
			last = time.Now()
			fmt.Fprintf(os.Stderr, "scanned %d tiles, changed %d, features removed %d\n", s.Scanned, s.Changed, s.FeaturesRemoved)
		},
	})
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "compacting file (needs free disk space about the size of the file)...")
	if err := db.Vacuum(); err != nil {
		return fmt.Errorf("vacuum: %w", err)
	}
	fmt.Printf("done in %s: scanned %d tiles, changed %d (%d deleted), features removed %d\n",
		time.Since(start).Round(time.Millisecond), st.Scanned, st.Changed, st.Deleted, st.FeaturesRemoved)
	return nil
}

// scanFile reads the file's layers and values before a menu opens. It tells the
// user first, because large files take a while.
func scanFile(db *mbtiles.DB, workers int) (scan.Schema, error) {
	fmt.Fprintln(os.Stderr, "Scanning the file for layers and values (this can take a while on large files)...")
	start := time.Now()
	last := time.Now()
	schema, err := scan.Run(db, scan.Options{
		Workers: workers,
		Progress: func(n int) {
			if time.Since(last) < 2*time.Second {
				return
			}
			last = time.Now()
			fmt.Fprintf(os.Stderr, "  %d tiles scanned\n", n)
		},
	})
	if err != nil {
		return scan.Schema{}, err
	}
	fmt.Fprintf(os.Stderr, "Scan finished in %s: %d layers.\n", time.Since(start).Round(time.Millisecond), len(schema.Layers))
	return schema, nil
}
