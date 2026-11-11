// Package scan reads an MBTiles file and lists its layers, fields, and values,
// so interactive menus can offer them as choices.
package scan

import (
	"fmt"
	"runtime"
	"sort"
	"sync"

	"github.com/paulmach/orb/encoding/mvt"

	"mapmygo/internal/mbtiles"
	"mapmygo/internal/source"
)

// MaxValues is the number of distinct values tracked per field. Fields with
// more distinct values (names, for example) are reported as TooMany and are
// only offered with the has / !has operators.
const MaxValues = 200

// Value is one distinct property value. Raw is normalised: numbers are float64.
type Value struct {
	Display string
	Raw     any
	Count   int
}

// Field is one property name within a layer.
type Field struct {
	Name    string
	TooMany bool
	Values  []Value // most frequent first; empty when TooMany
}

// Layer is one vector layer with its fields.
type Layer struct {
	Name     string
	Features int
	Fields   []Field
}

// Schema is what a scan found in a tile file.
type Schema struct {
	Layers []Layer
	Zooms  []int // zoom levels that contain tiles, ascending
}

// Layer returns the named layer, or false if the file does not contain it.
func (s Schema) Layer(name string) (Layer, bool) {
	for _, l := range s.Layers {
		if l.Name == name {
			return l, true
		}
	}
	return Layer{}, false
}

// Options controls a scan.
type Options struct {
	Workers   int
	BatchSize int
	Progress  func(tiles int)
}

// Run scans every tile in db. It decodes tiles on several goroutines and
// merges the results at the end.
func Run(db *mbtiles.DB, opts Options) (Schema, error) {
	if opts.Workers <= 0 {
		opts.Workers = runtime.NumCPU()
	}
	if opts.BatchSize <= 0 {
		opts.BatchSize = 2000
	}

	jobs := make(chan mbtiles.Tile, opts.Workers*4)
	aggs := make([]*agg, opts.Workers)
	errs := make([]error, opts.Workers)
	var wg sync.WaitGroup
	for w := 0; w < opts.Workers; w++ {
		aggs[w] = newAgg()
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for t := range jobs {
				if errs[w] != nil {
					continue
				}
				if err := aggs[w].addTile(t); err != nil {
					errs[w] = fmt.Errorf("tile %d/%d/%d: %w", t.Z, t.X, t.Y, err)
				}
			}
		}(w)
	}

	var after *mbtiles.Tile
	scanned := 0
	var pageErr error
	for {
		page, err := db.Page(0, 30, after, opts.BatchSize)
		if err != nil {
			pageErr = err
			break
		}
		if len(page) == 0 {
			break
		}
		for _, t := range page {
			jobs <- t
		}
		scanned += len(page)
		if opts.Progress != nil {
			opts.Progress(scanned)
		}
		last := page[len(page)-1]
		after = &last
	}
	close(jobs)
	wg.Wait()

	if pageErr != nil {
		return Schema{}, pageErr
	}
	for _, err := range errs {
		if err != nil {
			return Schema{}, err
		}
	}

	total := newAgg()
	for _, a := range aggs {
		total.merge(a)
	}
	return total.schema(), nil
}

// agg accumulates counts for one worker.
type agg struct {
	layers map[string]*layerAgg
	zooms  map[int]bool
}

type layerAgg struct {
	features int
	fields   map[string]*fieldAgg
}

type fieldAgg struct {
	tooMany bool
	values  map[string]*Value
}

func newAgg() *agg {
	return &agg{layers: map[string]*layerAgg{}, zooms: map[int]bool{}}
}

func (a *agg) addTile(t mbtiles.Tile) error {
	a.zooms[t.Z] = true
	raw, err := source.Decompress(t.Data, detectEncoding(t.Data))
	if err != nil {
		return err
	}
	layers, err := mvt.Unmarshal(raw)
	if err != nil {
		return err
	}
	for _, l := range layers {
		la := a.layers[l.Name]
		if la == nil {
			la = &layerAgg{fields: map[string]*fieldAgg{}}
			a.layers[l.Name] = la
		}
		for _, f := range l.Features {
			la.features++
			for k, v := range f.Properties {
				fa := la.fields[k]
				if fa == nil {
					fa = &fieldAgg{values: map[string]*Value{}}
					la.fields[k] = fa
				}
				if fa.tooMany {
					continue
				}
				nv := normalize(v)
				key := fmt.Sprintf("%T|%v", nv, nv)
				val := fa.values[key]
				if val == nil {
					if len(fa.values) >= MaxValues {
						fa.tooMany = true
						fa.values = nil
						continue
					}
					val = &Value{Display: fmt.Sprint(nv), Raw: nv}
					fa.values[key] = val
				}
				val.Count++
			}
		}
	}
	return nil
}

func (a *agg) merge(o *agg) {
	for z := range o.zooms {
		a.zooms[z] = true
	}
	for name, ol := range o.layers {
		la := a.layers[name]
		if la == nil {
			la = &layerAgg{fields: map[string]*fieldAgg{}}
			a.layers[name] = la
		}
		la.features += ol.features
		for field, of := range ol.fields {
			fa := la.fields[field]
			if fa == nil {
				fa = &fieldAgg{values: map[string]*Value{}}
				la.fields[field] = fa
			}
			if of.tooMany || fa.tooMany {
				fa.tooMany = true
				fa.values = nil
				continue
			}
			for key, ov := range of.values {
				if v := fa.values[key]; v != nil {
					v.Count += ov.Count
					continue
				}
				if len(fa.values) >= MaxValues {
					fa.tooMany = true
					fa.values = nil
					break
				}
				cp := *ov
				fa.values[key] = &cp
			}
		}
	}
}

func (a *agg) schema() Schema {
	var s Schema
	for name, la := range a.layers {
		l := Layer{Name: name, Features: la.features}
		for fname, fa := range la.fields {
			f := Field{Name: fname, TooMany: fa.tooMany}
			for _, v := range fa.values {
				f.Values = append(f.Values, *v)
			}
			sort.Slice(f.Values, func(i, j int) bool {
				if f.Values[i].Count != f.Values[j].Count {
					return f.Values[i].Count > f.Values[j].Count
				}
				return f.Values[i].Display < f.Values[j].Display
			})
			l.Fields = append(l.Fields, f)
		}
		sort.Slice(l.Fields, func(i, j int) bool { return l.Fields[i].Name < l.Fields[j].Name })
		s.Layers = append(s.Layers, l)
	}
	sort.Slice(s.Layers, func(i, j int) bool { return s.Layers[i].Name < s.Layers[j].Name })
	for z := range a.zooms {
		s.Zooms = append(s.Zooms, z)
	}
	sort.Ints(s.Zooms)
	return s
}

// normalize converts MVT value types to the JSON-compatible types used by filters.
func normalize(v any) any {
	switch n := v.(type) {
	case int:
		return float64(n)
	case int8:
		return float64(n)
	case int16:
		return float64(n)
	case int32:
		return float64(n)
	case int64:
		return float64(n)
	case uint:
		return float64(n)
	case uint8:
		return float64(n)
	case uint16:
		return float64(n)
	case uint32:
		return float64(n)
	case uint64:
		return float64(n)
	case float32:
		return float64(n)
	}
	return v
}

func detectEncoding(data []byte) source.Encoding {
	if len(data) >= 2 && data[0] == 0x1f && data[1] == 0x8b {
		return source.EncodingGzip
	}
	return source.EncodingNone
}
