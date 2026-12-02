// Package create runs the full conversion from OSM PBF files and ocean polygons
// to an MBTiles file. Every step reports progress through internal/progress.
package create

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"mapmygo/internal/classify"
	"mapmygo/internal/config"
	"mapmygo/internal/mbtiles"
	"mapmygo/internal/osm"
	"mapmygo/internal/progress"
	"mapmygo/internal/tiler"
)

// Options describes one conversion.
type Options struct {
	Inputs []string // PBF files and ocean polygon files, detected by content
	Output string
	Config config.Config

	// KeepTemp leaves the temporary files in place when the run ends, however it
	// ends. Their location is printed.
	KeepTemp bool
	// IgnoreStorageLimit runs even when the disk space estimate says there is not
	// enough; the space checks' errors become warnings.
	IgnoreStorageLimit bool
}

// Run builds the MBTiles file. It fails if Output already exists.
func Run(opts Options) error {
	cfg := opts.Config
	start := time.Now()
	if _, err := os.Stat(cfg.Output); err == nil {
		return fmt.Errorf("%s already exists", cfg.Output)
	}

	var db *mbtiles.DB
	batch := make([]mbtiles.Tile, 0, cfg.BatchSize)
	written := int64(0)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := db.Put(batch); err != nil {
			return err
		}
		written += int64(len(batch))
		batch = batch[:0]
		return nil
	}

	var tileStart time.Time
	err := Process(Job{
		Inputs:             opts.Inputs,
		Config:             cfg,
		TempPrefix:         "mmg-create-",
		KeepTemp:           opts.KeepTemp,
		IgnoreStorageLimit: opts.IgnoreStorageLimit,
		Begin: func(Result) (err error) {
			tileStart = time.Now()
			db, err = mbtiles.CreateBulk(cfg.Output)
			return err
		},
		// A half-written output file is removed.
		OnAbort: func() {
			removeOutput(cfg.Output)
		},
		Finish: func(res Result) error {
			if err := flush(); err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "    %d tiles written in %s\n", written, time.Since(tileStart).Round(time.Second))

			st := progress.Start("indexing tiles", "", 0)
			if err := db.Finish(); err != nil {
				st.Finish()
				return err
			}
			st.Finish()

			st = progress.Start("writing metadata", "", 0)
			defer st.Finish()
			meta, err := metadata(cfg, res)
			if err != nil {
				return err
			}
			return db.SetMetadata(meta)
		},
	}, func(t tiler.Tile) error {
		batch = append(batch, mbtiles.Tile{Z: t.Z, X: t.X, Y: t.Y, Data: t.Data})
		if len(batch) >= cfg.BatchSize {
			return flush()
		}
		return nil
	})
	if db != nil {
		db.Close()
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "done: %s in %s%s\n", cfg.Output, time.Since(start).Round(time.Second), progress.Cores(progress.CPUTime(), time.Since(start)))
	return nil
}

// readPass runs one pass over a PBF file with a progress stage counting bytes.
func readPass(data *osm.Data, path, name string, pass func(*osm.Data, string, *progress.Stage) error) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	st := progress.Start(name+": "+path, "bytes", info.Size())
	err = pass(data, path, st)
	st.Finish()
	return err
}

// Disk use, as multiples of the input PBF size. Measured on the Alabama and
// Tennessee extracts: node records take about 2.4x (16 bytes per node), way
// references about 1.3x (8 bytes per reference), and the output about 0.85x.
// Nodes are deleted once the references are resolved, so the peak is the larger of
// "nodes and references" and "references and output". The estimate is rounded up
// so that a run does not start and then fail partway.
const (
	nodeFactor   = 2.4
	refFactor    = 1.3
	outputFactor = 0.85
)

// peakFactor returns the estimated peak disk use per input byte.
func peakFactor() float64 {
	return max(nodeFactor+refFactor, refFactor+outputFactor)
}

// planDisk chooses the directory for the temporary files and checks that the
// disks have room for them and for the output. With --temp-dir that directory is
// the only choice. Otherwise the system temp directory is used if the estimate
// fits there, and the output file's directory if it does not (the system one is
// often a small RAM-backed tmpfs). With ignore set, a shortage is a warning.
func planDisk(cfg config.Config, pbfs []string, ignore bool) (string, error) {
	var pbfBytes int64
	for _, p := range pbfs {
		if info, err := os.Stat(p); err == nil {
			pbfBytes += info.Size()
		}
	}
	outDir := filepath.Dir(cfg.Output)
	peak := int64(float64(pbfBytes) * peakFactor())
	tempNeed := int64(float64(pbfBytes) * (nodeFactor + refFactor))
	outNeed := int64(float64(pbfBytes) * outputFactor)
	// Temporary files sharing a disk with the output also share its space.
	need := func(dir string) int64 {
		if sameDisk(dir, outDir) {
			return peak
		}
		return tempNeed
	}

	candidates := []string{cfg.TempDir}
	if cfg.TempDir == "" {
		candidates = []string{os.TempDir(), outDir}
	}
	chosen := ""
	for _, c := range candidates {
		if free := freeBytes(c); free < 0 || free >= need(c) {
			chosen = c
			break
		}
	}
	if chosen == "" {
		var msgs []string
		best := candidates[0]
		for _, c := range candidates {
			msgs = append(msgs, fmt.Sprintf("about %s needed in %s, %s free", humanBytes(need(c)), c, humanBytes(freeBytes(c))))
			if freeBytes(c) > freeBytes(best) {
				best = c
			}
		}
		msg := "not enough disk space: " + strings.Join(msgs, "; ")
		if !ignore {
			return "", fmt.Errorf("%s (use --temp-dir to choose another location, or --ignore-storage-limit to try anyway)", msg)
		}
		fmt.Fprintf(os.Stderr, "warning: %s; continuing because of --ignore-storage-limit\n", msg)
		chosen = best
	}

	if sameDisk(chosen, outDir) {
		fmt.Fprintf(os.Stderr, "disk: about %s needed, %s free in %s\n", humanBytes(peak), humanBytes(freeBytes(chosen)), chosen)
		return chosen, nil
	}
	if outFree := freeBytes(outDir); outFree >= 0 && outFree < outNeed {
		msg := fmt.Sprintf("not enough disk space for the output: about %s needed in %s, %s free", humanBytes(outNeed), outDir, humanBytes(outFree))
		if !ignore {
			return "", fmt.Errorf("%s (use --ignore-storage-limit to try anyway)", msg)
		}
		fmt.Fprintf(os.Stderr, "warning: %s; continuing because of --ignore-storage-limit\n", msg)
	}
	fmt.Fprintf(os.Stderr, "disk: about %s needed in %s (%s free), %s for the output\n",
		humanBytes(tempNeed), chosen, humanBytes(freeBytes(chosen)), humanBytes(outNeed))
	return chosen, nil
}

func humanBytes(n int64) string {
	const gb = 1 << 30
	if n < 0 {
		return "unknown"
	}
	return fmt.Sprintf("%.1f GB", float64(n)/gb)
}

// removeAll deletes dir, trying again a few times: worker goroutines that are
// still running when an interrupt arrives can add a file while it is being emptied.
func removeAll(dir string) {
	for i := 0; i < 10; i++ {
		os.RemoveAll(dir)
		if _, err := os.Stat(dir); err != nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	fmt.Fprintf(os.Stderr, "warning: could not remove temporary files in %s\n", dir)
}

// removeOutput deletes a half-written output file and the SQLite files beside it.
func removeOutput(path string) {
	for _, suffix := range []string{"", "-journal", "-wal", "-shm"} {
		os.Remove(path + suffix)
	}
}

// kindTables turns the layer and class settings into per-kind enabled flags and
// minimum zooms, indexed like classify.Kinds.
func kindTables(cfg config.Config) ([]bool, []int) {
	enabled, minZoom, _, _ := kindOptions(cfg)
	return enabled, minZoom
}

// kindOptions returns everything the tiler needs to know about each kind, indexed
// like classify.Kinds: whether it is drawn, the zoom it starts at, the zoom its
// layer starts at, and the area rule in force for it.
func kindOptions(cfg config.Config) (enabled []bool, minZoom, floor []int, area []classify.AreaRule) {
	n := len(classify.Kinds)
	enabled, minZoom, floor, area = make([]bool, n), make([]int, n), make([]int, n), make([]classify.AreaRule, n)
	for i, k := range classify.Kinds {
		minZoom[i], enabled[i] = cfg.ClassZoom(k)
		floor[i] = cfg.LayerFloor(k)
		area[i] = cfg.AreaRule(k)
	}
	return enabled, minZoom, floor, area
}

// LayerInfo describes one vector layer as listed in the metadata's vector_layers.
type LayerInfo struct {
	ID      string
	MinZoom int
	MaxZoom int
	Fields  map[string]string
}

// Layers returns the vector layers that the settings in res and cfg produce,
// sorted by id.
func Layers(cfg config.Config, res Result) []LayerInfo {
	layers := map[string]*LayerInfo{}
	for i, k := range classify.Kinds {
		if !res.Enabled[i] {
			continue
		}
		l := layers[k.Layer]
		if l == nil {
			l = &LayerInfo{ID: k.Layer, MinZoom: cfg.MaxZoom, Fields: map[string]string{"class": "String"}}
			layers[k.Layer] = l
		}
		l.MinZoom = min(l.MinZoom, res.MinZoom[i])
		l.MaxZoom = cfg.MaxZoom
		switch k.Layer {
		case "boundary":
			l.Fields["admin_level"] = "Number"
		case "poi", "place", "mountain_peak", "aerodrome_label":
			l.Fields["name"] = "String"
		case "housenumber":
			l.Fields["housenumber"] = "String"
		}
	}
	ids := make([]string, 0, len(layers))
	for id := range layers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]LayerInfo, 0, len(ids))
	for _, id := range ids {
		out = append(out, *layers[id])
	}
	return out
}

// metadata builds the MBTiles metadata, including the vector_layers list that
// clients and the style system use to see what each layer contains.
func metadata(cfg config.Config, res Result) (map[string]string, error) {
	var vectorLayers []map[string]any
	for _, l := range Layers(cfg, res) {
		vectorLayers = append(vectorLayers, map[string]any{
			"id":      l.ID,
			"fields":  l.Fields,
			"minzoom": l.MinZoom,
			"maxzoom": l.MaxZoom,
		})
	}
	jsonBlob, err := json.Marshal(map[string]any{"vector_layers": vectorLayers})
	if err != nil {
		return nil, err
	}

	bounds := "-180.0,-85.0511,180.0,85.0511"
	if res.HasBounds {
		b := res.Bounds
		bounds = fmt.Sprintf("%.7f,%.7f,%.7f,%.7f", b[0], b[1], b[2], b[3])
	}
	return map[string]string{
		"name":        cfg.Name,
		"format":      "pbf",
		"type":        "overlay",
		"version":     "2",
		"description": cfg.Name,
		"attribution": cfg.Attribution,
		"minzoom":     strconv.Itoa(cfg.MinZoom),
		"maxzoom":     strconv.Itoa(cfg.MaxZoom),
		"bounds":      bounds,
		"json":        string(jsonBlob),
	}, nil
}
