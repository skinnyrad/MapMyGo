// Package add adds data from OSM PBF files and ocean polygons to an existing
// MBTiles file. The data goes through the same pipeline as create; the tiles are
// then written into the file according to the conflict policy.
package add

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"mapmygo/internal/config"
	"mapmygo/internal/create"
	"mapmygo/internal/inputs"
	"mapmygo/internal/mbtiles"
	"mapmygo/internal/progress"
	"mapmygo/internal/tiler"
)

// Conflict policies for a tile that exists in the target and in the new data.
const (
	Replace = "replace"
	Merge   = "merge"
	Skip    = "skip"
)

// Options describes one add.
type Options struct {
	Target string
	Inputs []string // PBF files and ocean polygon files, detected by content
	Config config.Config

	// OceanScope says how far ocean polygons reach when no PBF file is given:
	// OceanRegional (the default), OceanBounded or OceanWorldwide.
	OceanScope string
	// OceanWorldZoom is the highest zoom at which OceanRegional covers the whole
	// world. Beyond it the ocean is only added inside the target's bounds.
	OceanWorldZoom int

	KeepTemp           bool
	IgnoreStorageLimit bool
}

// Ocean scopes for an add of ocean polygons without PBF files.
const (
	// OceanRegional adds the ocean at every zoom inside the target's bounds, and
	// over the whole world only up to OceanWorldZoom.
	OceanRegional = "regional"
	// OceanBounded adds the ocean only inside the target's bounds.
	OceanBounded = "bounded"
	// OceanWorldwide adds the ocean over the whole world at every zoom (full
	// detail worldwide). This makes
	// hundreds of millions of tiles at high zooms.
	OceanWorldwide = "worldwide"
)

// DefaultOceanWorldZoom is the default for Options.OceanWorldZoom.
const DefaultOceanWorldZoom = 6

// ResolveConflict turns the configured policy into a concrete one. The default
// merges, so that adding a neighbouring region keeps what the tiles on the
// border already hold. Replacing is for refreshing data that is already there.
func ResolveConflict(onConflict string) string {
	switch onConflict {
	case Replace, Skip:
		return onConflict
	}
	return Merge
}

// TargetZoomRange returns the zoom range of an MBTiles file: its metadata if
// present, else the zooms that have tiles.
func TargetZoomRange(path string) (lo, hi int, ok bool, err error) {
	db, err := mbtiles.Open(path)
	if err != nil {
		return 0, 0, false, err
	}
	defer db.Close()
	meta, err := db.Metadata()
	if err != nil {
		return 0, 0, false, err
	}
	lo, hi, ok = metaZoom(meta)
	if ok {
		return lo, hi, true, nil
	}
	return db.ZoomRange()
}

func metaZoom(meta map[string]string) (lo, hi int, ok bool) {
	l, err1 := strconv.Atoi(meta["minzoom"])
	h, err2 := strconv.Atoi(meta["maxzoom"])
	return l, h, err1 == nil && err2 == nil && l <= h
}

// stats counts what happened to the tiles.
type stats struct {
	added, merged, replaced, skipped, unchanged int64
}

func (s *stats) add(o stats) {
	s.added += o.added
	s.merged += o.merged
	s.replaced += o.replaced
	s.skipped += o.skipped
	s.unchanged += o.unchanged
}

// Run adds the inputs to the target.
func Run(opts Options) error {
	cfg := opts.Config
	cfg.Output = opts.Target // where disk space is planned
	start := time.Now()

	hasPBF, hasOcean := false, false
	for _, p := range opts.Inputs {
		k, err := inputs.Detect(p)
		if err != nil {
			return err
		}
		switch k {
		case inputs.PBF:
			hasPBF = true
		case inputs.Shapefile:
			hasOcean = true
		default:
			return fmt.Errorf("%s: %s is not a valid add input", p, k)
		}
	}
	mode := ResolveConflict(cfg.OnConflict)

	db, err := mbtiles.Open(opts.Target)
	if err != nil {
		return err
	}
	defer db.Close()
	meta, err := db.Metadata()
	if err != nil {
		return err
	}

	job := create.Job{
		Inputs:             opts.Inputs,
		Config:             cfg,
		TempPrefix:         "mmg-add-",
		KeepTemp:           opts.KeepTemp,
		IgnoreStorageLimit: opts.IgnoreStorageLimit,
	}
	// Ocean polygons with no PBF files have no area of their own. Unless the whole
	// world is asked for, the target's bounds are the area.
	keepBounds := false
	if hasOcean && !hasPBF {
		scope := opts.OceanScope
		if scope == "" {
			scope = OceanRegional
		}
		switch scope {
		case OceanWorldwide:
		case OceanRegional, OceanBounded:
			b, ok := parseBounds(meta["bounds"])
			if !ok {
				return fmt.Errorf("%s has no bounds in its metadata to limit the ocean to; use --ocean-area worldwide", opts.Target)
			}
			keepBounds = true
			if scope == OceanBounded {
				job.OceanArea = &b
			} else {
				job.Region, job.RegionZoom = &b, opts.OceanWorldZoom
			}
		default:
			return fmt.Errorf("unknown ocean scope %q", scope)
		}
	}

	var st stats
	var stMu sync.Mutex
	workers := cfg.Workers
	if workers <= 0 {
		workers = 1
	}
	batch := make([]mbtiles.Tile, 0, cfg.BatchSize)
	written := int64(0)

	// Looking up, merging and writing a batch happens on its own goroutine, so
	// the tile workers keep going while the database is busy. A few batches may
	// wait in the channel; beyond that the tiler is held back.
	var writeErr error // guarded by stMu
	batches := make(chan []mbtiles.Tile, 3)
	writerDone := make(chan struct{})
	var sendMu sync.Mutex
	closed := false
	startWriter := func() {
		go func() {
			defer close(writerDone)
			for b := range batches {
				stMu.Lock()
				failed := writeErr != nil
				stMu.Unlock()
				if failed {
					continue
				}
				puts, counts, err := resolve(db, b, mode, workers)
				if err == nil && len(puts) > 0 {
					err = db.Put(puts)
				}
				stMu.Lock()
				if err != nil {
					writeErr = err
				} else {
					st.add(counts)
					written += int64(len(puts))
				}
				stMu.Unlock()
			}
		}()
	}
	// stop ends the writer after the batches already queued. It is safe to call
	// more than once and from the interrupt handler.
	stop := func() {
		sendMu.Lock()
		if !closed {
			closed = true
			close(batches)
		}
		sendMu.Unlock()
		<-writerDone
	}
	flush := func() error {
		stMu.Lock()
		err := writeErr
		stMu.Unlock()
		if err != nil {
			return err
		}
		if len(batch) == 0 {
			return nil
		}
		b := batch
		batch = make([]mbtiles.Tile, 0, cfg.BatchSize)
		sendMu.Lock()
		defer sendMu.Unlock()
		if closed {
			return errors.New("stopped")
		}
		batches <- b
		return nil
	}

	// The metadata is brought up to date once, at the end or when the run stops
	// early, so that it describes whatever was written.
	var final sync.Once
	var finalErr error
	var result create.Result
	finalize := func() {
		final.Do(func() {
			stMu.Lock()
			n := written
			stMu.Unlock()
			if n == 0 {
				return
			}
			finalErr = widenMetadata(db, cfg, result, keepBounds)
		})
	}

	var tileStart time.Time
	job.Begin = func(res create.Result) error {
		result = res
		startWriter()
		tileStart = time.Now()
		return nil
	}
	job.OnAbort = func() {
		stop()
		finalize()
		stMu.Lock()
		n := written
		stMu.Unlock()
		fmt.Fprintf(os.Stderr, "stopped early: %d tiles were written to %s, which is still a valid file\n", n, opts.Target)
	}
	job.Finish = func(res create.Result) error {
		if err := flush(); err != nil {
			return err
		}
		stop()
		stMu.Lock()
		if writeErr != nil {
			defer stMu.Unlock()
			return writeErr
		}
		fmt.Fprintf(os.Stderr, "    %d tiles in %s (%d new, %d replaced, %d merged, %d skipped, %d unchanged)\n",
			written+st.skipped+st.unchanged, time.Since(tileStart).Round(time.Second), st.added, st.replaced, st.merged, st.skipped, st.unchanged)
		stMu.Unlock()
		p := progress.Start("writing metadata", "", 0)
		defer p.Finish()
		finalize()
		return finalErr
	}

	err = create.Process(job, func(t tiler.Tile) error {
		batch = append(batch, mbtiles.Tile{Z: t.Z, X: t.X, Y: t.Y, Data: t.Data})
		if len(batch) >= cfg.BatchSize {
			return flush()
		}
		return nil
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "done: %s in %s%s\n", opts.Target, time.Since(start).Round(time.Second), progress.Cores(progress.CPUTime(), time.Since(start)))
	return nil
}

// resolve decides, for each new tile, what to write under the policy. It returns
// the tiles to put.
func resolve(db *mbtiles.DB, batch []mbtiles.Tile, mode string, workers int) ([]mbtiles.Tile, stats, error) {
	var st stats
	if mode == Replace {
		// Whether a tile replaces one or is new is not worth a lookup per tile.
		st.added = int64(len(batch))
		return batch, st, nil
	}

	old, has, err := db.GetMany(batch)
	if err != nil {
		return nil, st, err
	}

	if mode == Skip {
		puts := batch[:0:0]
		for i, t := range batch {
			if has[i] {
				st.skipped++
				continue
			}
			st.added++
			puts = append(puts, t)
		}
		return puts, st, nil
	}

	// Merge: tiles that exist are merged on the workers.
	type result struct {
		data    []byte
		changed bool
		err     error
	}
	results := make([]result, len(batch))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < max(workers, 1); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				data, changed, err := mergeTiles(old[i], batch[i].Data)
				results[i] = result{data, changed, err}
			}
		}()
	}
	for i := range batch {
		if has[i] {
			jobs <- i
		}
	}
	close(jobs)
	wg.Wait()

	puts := batch[:0:0]
	for i, t := range batch {
		if !has[i] {
			st.added++
			puts = append(puts, t)
			continue
		}
		r := results[i]
		if r.err != nil {
			return nil, st, fmt.Errorf("tile %d/%d/%d: %w", t.Z, t.X, t.Y, r.err)
		}
		if !r.changed {
			st.unchanged++
			continue
		}
		st.merged++
		t.Data = r.data
		puts = append(puts, t)
	}
	return puts, st, nil
}

// widenMetadata updates the target's metadata to cover what was added: bounds
// and zoom range only grow, layers and their fields are united. Other keys are
// left alone. Ocean polygons with no PBF cover the whole world unless the
// target's bounds were kept (keepBounds).
func widenMetadata(db *mbtiles.DB, cfg config.Config, res create.Result, keepBounds bool) error {
	meta, err := db.Metadata()
	if err != nil {
		return err
	}
	out := map[string]string{}

	bounds, haveOld := parseBounds(meta["bounds"])
	add := [4]float64{-180, -85.0511, 180, 85.0511}
	if res.HasBounds {
		add = res.Bounds
	} else if keepBounds && haveOld {
		add = bounds // nothing beyond what the target already covers
	}
	if !haveOld {
		bounds = add
	} else {
		bounds = [4]float64{min(bounds[0], add[0]), min(bounds[1], add[1]), max(bounds[2], add[2]), max(bounds[3], add[3])}
	}
	out["bounds"] = fmt.Sprintf("%.7f,%.7f,%.7f,%.7f", bounds[0], bounds[1], bounds[2], bounds[3])

	lo, hi := cfg.MinZoom, cfg.MaxZoom
	if l, h, ok := metaZoom(meta); ok {
		lo, hi = min(lo, l), max(hi, h)
	}
	out["minzoom"], out["maxzoom"] = strconv.Itoa(lo), strconv.Itoa(hi)

	blob, err := mergeLayers(meta["json"], create.Layers(cfg, res))
	if err != nil {
		return err
	}
	out["json"] = blob
	return db.SetMetadata(out)
}

// mergeLayers adds layers to the vector_layers list in an existing json metadata
// value, keeping everything else in it.
func mergeLayers(existing string, layers []create.LayerInfo) (string, error) {
	doc := map[string]any{}
	if strings.TrimSpace(existing) != "" {
		if err := json.Unmarshal([]byte(existing), &doc); err != nil {
			return "", fmt.Errorf("the target's json metadata is not valid: %w", err)
		}
	}
	list, _ := doc["vector_layers"].([]any)
	index := map[string]map[string]any{}
	for _, v := range list {
		if m, ok := v.(map[string]any); ok {
			if id, ok := m["id"].(string); ok {
				index[id] = m
			}
		}
	}
	for _, l := range layers {
		m := index[l.ID]
		if m == nil {
			m = map[string]any{"id": l.ID, "fields": map[string]any{}, "minzoom": l.MinZoom, "maxzoom": l.MaxZoom}
			index[l.ID] = m
			list = append(list, m)
		}
		fields, _ := m["fields"].(map[string]any)
		if fields == nil {
			fields = map[string]any{}
			m["fields"] = fields
		}
		for k, v := range l.Fields {
			if _, ok := fields[k]; !ok {
				fields[k] = v
			}
		}
		if z, ok := m["minzoom"].(float64); ok {
			m["minzoom"] = min(int(z), l.MinZoom)
		} else {
			m["minzoom"] = l.MinZoom
		}
		if z, ok := m["maxzoom"].(float64); ok {
			m["maxzoom"] = max(int(z), l.MaxZoom)
		} else {
			m["maxzoom"] = l.MaxZoom
		}
	}
	sort.SliceStable(list, func(i, j int) bool {
		a, _ := list[i].(map[string]any)["id"].(string)
		b, _ := list[j].(map[string]any)["id"].(string)
		return a < b
	})
	doc["vector_layers"] = list
	out, err := json.Marshal(doc)
	return string(out), err
}

// parseBounds reads "west,south,east,north".
func parseBounds(s string) ([4]float64, bool) {
	parts := strings.Split(s, ",")
	if len(parts) != 4 {
		return [4]float64{}, false
	}
	var b [4]float64
	for i, p := range parts {
		v, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
		if err != nil {
			return [4]float64{}, false
		}
		b[i] = v
	}
	return b, true
}
