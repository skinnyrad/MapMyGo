// Package create runs the full conversion from OSM PBF files and ocean polygons
// to an MBTiles file. Every step reports progress through internal/progress.
package create

import (
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"syscall"
	"time"

	"mapmygo/internal/classify"
	"mapmygo/internal/config"
	"mapmygo/internal/inputs"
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
}

// Run builds the MBTiles file. It fails if Output already exists.
func Run(opts Options) error {
	cfg := opts.Config
	workers := cfg.Workers
	if workers <= 0 {
		workers = runtime.NumCPU()
	}
	start := time.Now()

	// The memory limit is a soft target: the garbage collector works harder as
	// the heap nears it. Node and reference data live in memory-mapped files, so
	// they are paged by the operating system rather than held in the heap.
	limit := cfg.MemoryLimitGB
	if limit <= 0 {
		limit = config.Default().MemoryLimitGB
	}
	debug.SetMemoryLimit(int64(limit) << 30)

	var pbfs, oceans []string
	for _, p := range opts.Inputs {
		k, err := inputs.Detect(p)
		if err != nil {
			return err
		}
		switch k {
		case inputs.PBF:
			pbfs = append(pbfs, p)
		case inputs.Shapefile:
			oceans = append(oceans, p)
		default:
			return fmt.Errorf("%s: %s is not a valid create input", p, k)
		}
	}
	if len(pbfs) == 0 && len(oceans) == 0 {
		return fmt.Errorf("no inputs given")
	}
	if _, err := os.Stat(cfg.Output); err == nil {
		return fmt.Errorf("%s already exists", cfg.Output)
	}

	if err := checkDisk(cfg, pbfs, workers); err != nil {
		return err
	}

	tempDir, cleanup, err := makeTempDir(cfg.TempDir)
	if err != nil {
		return err
	}
	defer cleanup()
	// Remove the temporary files if the run is interrupted, so they are not left behind.
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(interrupts)
	go func() {
		if _, ok := <-interrupts; ok {
			cleanup()
			os.Exit(130)
		}
	}()
	fmt.Fprintf(os.Stderr, "temporary files: %s\nmemory limit: %d GB, workers: %d\n", tempDir, limit, workers)

	data, err := osm.NewData(tempDir, workers)
	if err != nil {
		return err
	}
	data.SetMemoryBudget(int64(limit) << 30)
	defer data.Close()

	// Every input's nodes are read before any input's ways, so a way can use
	// nodes from a neighbouring file.
	for _, pass := range []struct {
		name string
		fn   func(*osm.Data, string, *progress.Stage) error
	}{
		{"pass 1 of 3: relations", (*osm.Data).ReadRelations},
		{"pass 2 of 3: nodes", (*osm.Data).ReadNodes},
		{"pass 3 of 3: ways", (*osm.Data).ReadWays},
	} {
		for _, p := range pbfs {
			if err := readPass(data, p, pass.name, pass.fn); err != nil {
				return err
			}
		}
	}
	st := progress.Start("finishing reads", "items", 0)
	if err := data.Finalize(); err != nil {
		st.Finish()
		return err
	}
	st.Finish()
	// Node ids become positions here, either by sweeping the node files or, when
	// they were looked up while reading, by checking the result. The node files
	// are not needed after that, so their disk space is returned before the tiles
	// are written.
	if err := data.Resolve(progress.Start); err != nil {
		return err
	}
	if err := data.ReleaseNodes(); err != nil {
		return err
	}
	// Drawing reads each way's references from wherever they are in the file. When
	// the file is too big for memory, put them in location order first.
	if err := data.Reorder(progress.Start); err != nil {
		return err
	}

	for _, p := range oceans {
		st := progress.Start("ocean polygons: "+p, "shapes", 0)
		n, err := data.ReadOcean(p, st)
		st.Finish()
		fmt.Fprintf(os.Stderr, "    %d polygons overlap the input area\n", n)
		if err != nil {
			return err
		}
	}

	st = progress.Start("assembling multipolygons", "relations", int64(data.RelationCount()))
	if err := data.BuildRelations(st); err != nil {
		st.Finish()
		return err
	}
	st.Finish()

	enabled, minZoom, floor, area := kindOptions(cfg)
	db, err := mbtiles.CreateBulk(cfg.Output)
	if err != nil {
		return err
	}
	defer db.Close()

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

	tileStart := time.Now()
	_, err = tiler.Generate(data, tiler.Options{
		MinZoom:     cfg.MinZoom,
		MaxZoom:     cfg.MaxZoom,
		Workers:     workers,
		KindEnabled: enabled,
		KindMinZoom: minZoom,
		KindFloor:   floor,
		KindArea:    area,
		StartStage: func(total int64) *progress.Stage {
			return progress.Start("writing tiles", "jobs", total)
		},
		Report: os.Stderr,
	}, func(t tiler.Tile) error {
		batch = append(batch, mbtiles.Tile{Z: t.Z, X: t.X, Y: t.Y, Data: t.Data})
		if len(batch) >= cfg.BatchSize {
			return flush()
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := flush(); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "    %d tiles written in %s\n", written, time.Since(tileStart).Round(time.Second))

	st = progress.Start("indexing tiles", "", 0)
	if err := db.Finish(); err != nil {
		st.Finish()
		return err
	}
	st.Finish()

	st = progress.Start("writing metadata", "", 0)
	meta, err := metadata(cfg, data, enabled, minZoom)
	if err != nil {
		st.Finish()
		return err
	}
	if err := db.SetMetadata(meta); err != nil {
		st.Finish()
		return err
	}
	st.Finish()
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

// checkDisk refuses to start when the estimated temporary and output space
// exceeds what is free. Unknown free space (some platforms) skips the check.
// The temporary directory and the output may be on different disks, so each is
// checked against its own share.
func checkDisk(cfg config.Config, pbfs []string, workers int) error {
	var pbfBytes int64
	for _, p := range pbfs {
		if info, err := os.Stat(p); err == nil {
			pbfBytes += info.Size()
		}
	}
	dir := cfg.TempDir
	if dir == "" {
		dir = os.TempDir()
	}
	outDir := filepath.Dir(cfg.Output)
	need := int64(float64(pbfBytes) * peakFactor())
	free := freeBytes(dir)
	if free < 0 {
		return nil
	}
	if sameDisk(dir, outDir) {
		if free < need {
			return fmt.Errorf("not enough disk space: about %s needed in %s, %s free (use --temp-dir to choose another location)",
				humanBytes(need), dir, humanBytes(free))
		}
		fmt.Fprintf(os.Stderr, "disk: about %s needed, %s free in %s\n", humanBytes(need), humanBytes(free), dir)
		return nil
	}
	tempNeed := int64(float64(pbfBytes) * (nodeFactor + refFactor))
	outNeed := int64(float64(pbfBytes) * outputFactor)
	if free < tempNeed {
		return fmt.Errorf("not enough disk space: about %s needed in %s, %s free (use --temp-dir to choose another location)",
			humanBytes(tempNeed), dir, humanBytes(free))
	}
	if outFree := freeBytes(outDir); outFree >= 0 && outFree < outNeed {
		return fmt.Errorf("not enough disk space for the output: about %s needed in %s, %s free",
			humanBytes(outNeed), outDir, humanBytes(outFree))
	}
	fmt.Fprintf(os.Stderr, "disk: about %s needed in %s (%s free), %s for the output\n",
		humanBytes(tempNeed), dir, humanBytes(free), humanBytes(outNeed))
	return nil
}

func humanBytes(n int64) string {
	const gb = 1 << 30
	return fmt.Sprintf("%.1f GB", float64(n)/gb)
}

func makeTempDir(parent string) (string, func(), error) {
	dir, err := os.MkdirTemp(parent, "mmg-create-")
	if err != nil {
		return "", nil, err
	}
	return dir, func() { os.RemoveAll(dir) }, nil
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

// metadata builds the MBTiles metadata, including the vector_layers list that
// clients and the style system use to see what each layer contains.
func metadata(cfg config.Config, data *osm.Data, enabled []bool, minZoom []int) (map[string]string, error) {
	type layerInfo struct {
		id      string
		minZoom int
		maxZoom int
		fields  map[string]string
	}
	layers := map[string]*layerInfo{}
	for i, k := range classify.Kinds {
		if !enabled[i] {
			continue
		}
		l := layers[k.Layer]
		if l == nil {
			l = &layerInfo{id: k.Layer, minZoom: cfg.MaxZoom, fields: map[string]string{"class": "String"}}
			layers[k.Layer] = l
		}
		l.minZoom = min(l.minZoom, minZoom[i])
		l.maxZoom = cfg.MaxZoom
		switch k.Layer {
		case "boundary":
			l.fields["admin_level"] = "Number"
		case "poi", "place", "mountain_peak", "aerodrome_label":
			l.fields["name"] = "String"
		case "housenumber":
			l.fields["housenumber"] = "String"
		}
	}

	ids := make([]string, 0, len(layers))
	for id := range layers {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var vectorLayers []map[string]any
	for _, id := range ids {
		l := layers[id]
		vectorLayers = append(vectorLayers, map[string]any{
			"id":      l.id,
			"fields":  l.fields,
			"minzoom": l.minZoom,
			"maxzoom": l.maxZoom,
		})
	}
	jsonBlob, err := json.Marshal(map[string]any{"vector_layers": vectorLayers})
	if err != nil {
		return nil, err
	}

	bounds := "-180.0,-85.0511,180.0,85.0511"
	if data.HasBounds() {
		b := data.Bounds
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
