// Package edit changes the contents of an existing MBTiles file.
package edit

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"sync"

	"github.com/paulmach/orb/encoding/mvt"
	"github.com/paulmach/orb/geojson"

	"mapmygo/internal/config"
	"mapmygo/internal/mbtiles"
	"mapmygo/internal/render"
	"mapmygo/internal/source"
	"mapmygo/internal/style"
)

const maxZoom = 30

// Rule removes features from one layer at a range of zoom levels. A nil
// filter removes every feature in the layer.
type Rule struct {
	Layer      string
	Filter     func(style.Feature) bool
	MinZ, MaxZ int
}

// CompileRules turns configuration rules into executable rules.
func CompileRules(in []config.Rule) ([]Rule, error) {
	out := make([]Rule, 0, len(in))
	for i, r := range in {
		if r.Layer == "" {
			return nil, fmt.Errorf("rule %d: layer is required", i+1)
		}
		if r.Action != "" && r.Action != "remove" {
			return nil, fmt.Errorf("rule %d: unsupported action %q (only \"remove\")", i+1, r.Action)
		}
		rule := Rule{Layer: r.Layer, MinZ: 0, MaxZ: maxZoom}
		if len(r.Zoom) == 2 {
			rule.MinZ, rule.MaxZ = r.Zoom[0], r.Zoom[1]
		} else if len(r.Zoom) != 0 {
			return nil, fmt.Errorf("rule %d: zoom must be [min, max]", i+1)
		}
		if rule.MinZ > rule.MaxZ {
			return nil, fmt.Errorf("rule %d: zoom min %d is above max %d", i+1, rule.MinZ, rule.MaxZ)
		}
		if r.Where != nil {
			raw, err := json.Marshal(r.Where)
			if err != nil {
				return nil, fmt.Errorf("rule %d: where: %w", i+1, err)
			}
			f, err := style.CompileFilter(raw)
			if err != nil {
				return nil, fmt.Errorf("rule %d: where: %w", i+1, err)
			}
			rule.Filter = f
		}
		out = append(out, rule)
	}
	return out, nil
}

// Stats reports what a Remove run changed.
type Stats struct {
	Scanned         int
	Changed         int
	Deleted         int
	FeaturesRemoved int
}

// Options controls how Remove runs.
type Options struct {
	Workers   int
	BatchSize int
	Progress  func(Stats)
}

// Remove applies rules to every tile in db. Tiles that lose all features are deleted.
func Remove(db *mbtiles.DB, rules []Rule, opts Options) (Stats, error) {
	var st Stats
	if len(rules) == 0 {
		return st, errors.New("no rules given")
	}
	if opts.Workers <= 0 {
		opts.Workers = runtime.NumCPU()
	}
	if opts.BatchSize <= 0 {
		opts.BatchSize = 5000
	}

	minZ, maxZ := rules[0].MinZ, rules[0].MaxZ
	for _, r := range rules[1:] {
		minZ = min(minZ, r.MinZ)
		maxZ = max(maxZ, r.MaxZ)
	}

	var after *mbtiles.Tile
	for {
		page, err := db.Page(minZ, maxZ, after, opts.BatchSize)
		if err != nil {
			return st, err
		}
		if len(page) == 0 {
			break
		}
		results := processPage(page, rules, opts.Workers)

		var puts, dels []mbtiles.Tile
		for i, res := range results {
			st.Scanned++
			if res.err != nil {
				return st, fmt.Errorf("tile %d/%d/%d: %w", page[i].Z, page[i].X, page[i].Y, res.err)
			}
			if !res.changed {
				continue
			}
			st.Changed++
			st.FeaturesRemoved += res.removed
			t := page[i]
			if res.empty {
				dels = append(dels, mbtiles.Tile{Z: t.Z, X: t.X, Y: t.Y})
				st.Deleted++
			} else {
				puts = append(puts, mbtiles.Tile{Z: t.Z, X: t.X, Y: t.Y, Data: res.data})
			}
		}
		if err := db.Put(puts); err != nil {
			return st, err
		}
		if err := db.Delete(dels); err != nil {
			return st, err
		}
		if opts.Progress != nil {
			opts.Progress(st)
		}
		last := page[len(page)-1]
		after = &last
	}
	return st, nil
}

type result struct {
	data    []byte
	changed bool
	empty   bool
	removed int
	err     error
}

// processPage decodes and edits a page of tiles concurrently. Results keep the page order.
func processPage(page []mbtiles.Tile, rules []Rule, workers int) []result {
	results := make([]result, len(page))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				results[i] = editTile(page[i], rules)
			}
		}()
	}
	for i := range page {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	return results
}

func editTile(t mbtiles.Tile, rules []Rule) result {
	var applicable []Rule
	for _, r := range rules {
		if t.Z >= r.MinZ && t.Z <= r.MaxZ {
			applicable = append(applicable, r)
		}
	}
	if len(applicable) == 0 {
		return result{}
	}

	raw, err := gunzipIfNeeded(t.Data)
	if err != nil {
		return result{err: err}
	}
	layers, err := mvt.Unmarshal(raw)
	if err != nil {
		return result{err: fmt.Errorf("decode mvt: %w", err)}
	}

	removed := 0
	for _, l := range layers {
		var keep = l.Features[:0]
		for _, f := range l.Features {
			if matchesAny(applicable, l.Name, f, t.Z) {
				removed++
				continue
			}
			keep = append(keep, f)
		}
		l.Features = keep
	}
	if removed == 0 {
		return result{}
	}

	empty := true
	for _, l := range layers {
		if len(l.Features) > 0 {
			empty = false
			break
		}
	}
	if empty {
		return result{changed: true, empty: true, removed: removed}
	}

	out, err := mvt.Marshal(layers)
	if err != nil {
		return result{err: fmt.Errorf("encode mvt: %w", err)}
	}
	data, err := gzipBytes(out)
	if err != nil {
		return result{err: err}
	}
	return result{data: data, changed: true, removed: removed}
}

func matchesAny(rules []Rule, layer string, f *geojson.Feature, z int) bool {
	for _, r := range rules {
		if r.Layer != layer {
			continue
		}
		if r.Filter == nil {
			return true
		}
		sf := style.Feature{
			Properties: f.Properties,
			GeomType:   render.GeomType(f.Geometry),
			Zoom:       float64(z),
		}
		if r.Filter(sf) {
			return true
		}
	}
	return false
}

func gunzipIfNeeded(data []byte) ([]byte, error) {
	if len(data) >= 2 && data[0] == 0x1f && data[1] == 0x8b {
		return source.Decompress(data, source.EncodingGzip)
	}
	return data, nil
}

func gzipBytes(data []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := io.Copy(zw, bytes.NewReader(data)); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
