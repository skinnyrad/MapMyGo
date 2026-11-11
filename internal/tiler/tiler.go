// Package tiler cuts features into vector tiles.
//
// The world is split into 64x64 buckets, one per zoom 6 tile. Each bucket
// holds the features that touch it, and buckets are processed in parallel. For
// each zoom from 6 up, a bucket lists which of its tiles each feature touches,
// sorts that list, and encodes one tile per group. Zooms below 6 are small and
// are handled as one extra job. Finished tiles go to a single writer, so the
// database never sees concurrent writes.
package tiler

import (
	"bytes"
	"compress/gzip"
	"io"
	"math"
	"runtime"
	"slices"
	"sync"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/clip"
	"github.com/paulmach/orb/encoding/mvt"
	"github.com/paulmach/orb/geojson"
	"github.com/paulmach/orb/planar"
	"github.com/paulmach/orb/simplify"

	"mapmygo/internal/classify"
	"mapmygo/internal/progress"
)

const (
	extent = mvt.DefaultExtent // 4096
	// buffer keeps geometry slightly outside each tile so lines and fills meet at the edges.
	buffer = 128
	// simplifyTolerance removes detail below about half a 256px pixel.
	simplifyTolerance = 8.0
	// minArea drops polygons smaller than about a quarter of a 256px pixel.
	minArea = 64.0

	bucketZoom = 6
	bucketSide = 1 << bucketZoom // buckets per side
	// boxEpsilon widens feature boxes so float32 rounding never drops a tile.
	boxEpsilon = 1e-6
)

// Source provides features. Index i ranges over [0, Len()).
type Source interface {
	Len() int
	Box(i int) [4]float32 // world coordinates: minX, minY, maxX, maxY
	Kind(i int) uint8     // index into classify.Kinds; values out of range are skipped
	Attr(i int) uint8
	Name(i int) string       // "" when the feature has no name
	Geom(i int) orb.Geometry // world coordinates; nil when unusable
}

// Options controls tile generation.
type Options struct {
	MinZoom, MaxZoom int
	Workers          int
	// KindEnabled and KindMinZoom are indexed like classify.Kinds.
	KindEnabled []bool
	KindMinZoom []int
	// StartStage is called once with the total work (feature-tile pairs) so the
	// caller can start a progress stage. It may be nil.
	StartStage func(total int64) *progress.Stage
}

// Tile is one encoded, gzip-compressed vector tile.
type Tile struct {
	Z, X, Y int
	Data    []byte
}

// Stats summarises a generation run.
type Stats struct {
	Pairs int64
	Tiles int64
}

type pair struct {
	key uint64 // tile x in the high 32 bits, tile y in the low 32 bits
	idx uint32
}

// Generate encodes every tile for the source and calls emit once per tile.
// emit is called from a single goroutine.
func Generate(src Source, opts Options, emit func(Tile) error) (Stats, error) {
	if len(opts.KindEnabled) != len(classify.Kinds) || len(opts.KindMinZoom) != len(classify.Kinds) {
		return Stats{}, errString("tiler: kind tables must match classify.Kinds")
	}
	if opts.Workers <= 0 {
		opts.Workers = runtime.NumCPU()
	}
	if opts.MaxZoom < opts.MinZoom {
		return Stats{}, nil
	}

	eligible := make([]bool, src.Len())
	for i := range eligible {
		k := src.Kind(i)
		eligible[i] = int(k) < len(classify.Kinds) && opts.KindEnabled[k] && opts.KindMinZoom[k] <= opts.MaxZoom
	}

	// Features for zooms below the bucket zoom, and features for each bucket.
	var rootList []uint32
	rootMax := min(opts.MaxZoom, bucketZoom-1)
	buckets := make([][]uint32, bucketSide*bucketSide)
	bucketsUsed := opts.MaxZoom >= bucketZoom
	for i := range eligible {
		if !eligible[i] {
			continue
		}
		k := src.Kind(i)
		if opts.MinZoom < bucketZoom && opts.KindMinZoom[k] <= rootMax {
			rootList = append(rootList, uint32(i))
		}
		if !bucketsUsed {
			continue
		}
		b := src.Box(i)
		x0, x1, y0, y1 := tileRange(b, bucketZoom, bucketSide-1)
		for bx := x0; bx <= x1; bx++ {
			for by := y0; by <= y1; by++ {
				buckets[bx*bucketSide+by] = append(buckets[bx*bucketSide+by], uint32(i))
			}
		}
	}

	total := countPairs(src, opts, eligible, rootList, buckets)
	var stage *progress.Stage
	if opts.StartStage != nil {
		stage = opts.StartStage(total)
	}
	stats := Stats{Pairs: total}

	type work struct {
		root bool
		bx   int
		by   int
	}
	var jobs []work
	if len(rootList) > 0 {
		jobs = append(jobs, work{root: true})
	}
	if bucketsUsed {
		for bx := 0; bx < bucketSide; bx++ {
			for by := 0; by < bucketSide; by++ {
				if len(buckets[bx*bucketSide+by]) > 0 {
					jobs = append(jobs, work{bx: bx, by: by})
				}
			}
		}
	}

	results := make(chan []Tile, opts.Workers*2)
	errCh := make(chan error, 1)
	jobCh := make(chan work)
	var wg sync.WaitGroup
	for w := 0; w < opts.Workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobCh {
				var list []uint32
				var zlo, zhi, bx, by int
				if j.root {
					list, zlo, zhi = rootList, max(opts.MinZoom, 0), rootMax
				} else {
					list = buckets[j.bx*bucketSide+j.by]
					zlo, zhi = max(opts.MinZoom, bucketZoom), opts.MaxZoom
					bx, by = j.bx, j.by
				}
				tiles, err := runJob(src, opts, eligible, list, zlo, zhi, bx, by, j.root, stage)
				if err != nil {
					select {
					case errCh <- err:
					default:
					}
					continue
				}
				results <- tiles
			}
		}()
	}
	go func() {
		for _, j := range jobs {
			jobCh <- j
		}
		close(jobCh)
		wg.Wait()
		close(results)
	}()

	var emitErr error
	for batch := range results {
		for _, t := range batch {
			if emitErr != nil {
				break
			}
			if err := emit(t); err != nil {
				emitErr = err
				break
			}
			stats.Tiles++
		}
	}
	if emitErr != nil {
		return stats, emitErr
	}
	select {
	case err := <-errCh:
		return stats, err
	default:
	}
	if stage != nil {
		stage.Finish()
	}
	return stats, nil
}

type errString string

func (e errString) Error() string { return string(e) }

// runJob encodes the tiles for one bucket, or for the root zooms.
func runJob(src Source, opts Options, eligible []bool, list []uint32, zlo, zhi, bx, by int, root bool, stage *progress.Stage) ([]Tile, error) {
	var out []Tile
	for z := zlo; z <= zhi; z++ {
		pairs := buildPairs(src, z, list, bx, by, root, opts.KindMinZoom)
		slices.SortFunc(pairs, func(a, b pair) int {
			switch {
			case a.key < b.key:
				return -1
			case a.key > b.key:
				return 1
			}
			return 0
		})
		for i := 0; i < len(pairs); {
			k := pairs[i].key
			j := i
			for j < len(pairs) && pairs[j].key == k {
				j++
			}
			idx := make([]uint32, 0, j-i)
			for _, p := range pairs[i:j] {
				idx = append(idx, p.idx)
			}
			data, err := encodeTile(src, z, int(k>>32), int(k&0xffffffff), idx)
			if err != nil {
				return nil, err
			}
			if data != nil {
				out = append(out, Tile{Z: z, X: int(k >> 32), Y: int(k & 0xffffffff), Data: data})
			}
			if stage != nil {
				stage.Add(int64(j - i))
			}
			i = j
		}
	}
	return out, nil
}

// buildPairs lists every (tile, feature) pair at zoom z inside the bucket.
func buildPairs(src Source, z int, list []uint32, bx, by int, root bool, kindMin []int) []pair {
	scale := math.Ldexp(1, z)
	x0, x1, y0, y1 := 0, int(scale)-1, 0, int(scale)-1
	if !root {
		sub := z - bucketZoom
		x0, x1 = bx<<sub, ((bx+1)<<sub)-1
		y0, y1 = by<<sub, ((by+1)<<sub)-1
	}
	var pairs []pair
	for _, i := range list {
		if kindMin[src.Kind(int(i))] > z {
			continue
		}
		b := src.Box(int(i))
		tx0, tx1, ty0, ty1 := tileRange(b, z, int(scale)-1)
		tx0, tx1 = max(tx0, x0), min(tx1, x1)
		ty0, ty1 = max(ty0, y0), min(ty1, y1)
		for x := tx0; x <= tx1; x++ {
			for y := ty0; y <= ty1; y++ {
				pairs = append(pairs, pair{key: uint64(x)<<32 | uint64(y), idx: i})
			}
		}
	}
	return pairs
}

// countPairs counts the work for the progress stage without building it.
func countPairs(src Source, opts Options, eligible []bool, rootList []uint32, buckets [][]uint32) int64 {
	var total int64
	rootMax := min(opts.MaxZoom, bucketZoom-1)
	for z := max(opts.MinZoom, 0); z <= rootMax && len(rootList) > 0; z++ {
		total += int64(len(buildPairs(src, z, rootList, 0, 0, true, opts.KindMinZoom)))
	}
	if opts.MaxZoom < bucketZoom {
		return total
	}
	for bx := 0; bx < bucketSide; bx++ {
		for by := 0; by < bucketSide; by++ {
			list := buckets[bx*bucketSide+by]
			if len(list) == 0 {
				continue
			}
			for z := max(opts.MinZoom, bucketZoom); z <= opts.MaxZoom; z++ {
				total += int64(len(buildPairs(src, z, list, bx, by, false, opts.KindMinZoom)))
			}
		}
	}
	return total
}

// tileRange returns the tile index range at zoom z that a box touches, clamped to [0, maxIdx].
func tileRange(b [4]float32, z, maxIdx int) (x0, x1, y0, y1 int) {
	scale := math.Ldexp(1, z)
	clamp := func(v float64) int {
		t := int(math.Floor(v))
		if t < 0 {
			return 0
		}
		if t > maxIdx {
			return maxIdx
		}
		return t
	}
	x0 = clamp(float64(b[0]) * scale)
	x1 = clamp((float64(b[2]) + boxEpsilon) * scale)
	y0 = clamp(float64(b[1]) * scale)
	y1 = clamp((float64(b[3]) + boxEpsilon) * scale)
	return
}

// encodeTile clips, simplifies, and encodes the features of one tile. It returns
// nil when nothing is left to draw.
func encodeTile(src Source, z, tx, ty int, idx []uint32) ([]byte, error) {
	scale := math.Ldexp(1, z)
	ox, oy := float64(tx), float64(ty)
	bound := orb.Bound{Min: orb.Point{-buffer, -buffer}, Max: orb.Point{extent + buffer, extent + buffer}}
	simp := simplify.DouglasPeucker(simplifyTolerance)

	layers := map[string]*mvt.Layer{}
	for _, i := range idx {
		k := src.Kind(int(i))
		kind := classify.Kinds[k]
		geom := src.Geom(int(i))
		if geom == nil {
			continue
		}
		g := project(geom, ox, oy, scale)
		if p, isPoint := g.(orb.Point); isPoint {
			if p[0] < -buffer || p[1] < -buffer || p[0] > extent+buffer || p[1] > extent+buffer {
				continue
			}
		} else {
			g = clip.Geometry(bound, g)
			if g == nil {
				continue
			}
			g = dropDegenerate(simp.Simplify(g))
			if g == nil {
				continue
			}
		}

		feat := geojson.NewFeature(g)
		feat.Properties = properties(src, int(i), k)

		l := layers[kind.Layer]
		if l == nil {
			l = &mvt.Layer{Name: kind.Layer, Version: 2, Extent: extent}
			layers[kind.Layer] = l
		}
		l.Features = append(l.Features, feat)
	}
	if len(layers) == 0 {
		return nil, nil
	}
	var ls mvt.Layers
	for _, l := range layers {
		ls = append(ls, l)
	}
	raw, err := mvt.Marshal(ls)
	if err != nil {
		return nil, err
	}
	return gzipFast(raw)
}

// gzipWriters reuses gzip writers. Creating one allocates about a megabyte of
// compressor state, which dominated the cost of encoding small tiles.
var gzipWriters = sync.Pool{
	New: func() any {
		zw, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		return zw
	},
}

// gzipFast compresses at the fastest gzip level. Tile encoding is CPU-bound, and
// the level-1 output is only slightly larger than the default level's.
func gzipFast(data []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw := gzipWriters.Get().(*gzip.Writer)
	defer gzipWriters.Put(zw)
	zw.Reset(&buf)
	if _, err := zw.Write(data); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// classProps holds the properties shared by every feature of a kind that has
// only a class. Encoding only reads them, so they can be shared between tiles.
var classProps = func() []geojson.Properties {
	out := make([]geojson.Properties, len(classify.Kinds))
	for i, k := range classify.Kinds {
		out[i] = geojson.Properties{"class": k.Class}
	}
	return out
}()

// properties returns the properties of feature i, which has kind k.
func properties(src Source, i int, k uint8) geojson.Properties {
	kind := classify.Kinds[k]
	attr := src.Attr(i)
	name := src.Name(i)
	if (kind.Layer != "boundary" || attr == 0) && name == "" {
		return classProps[k]
	}
	props := geojson.Properties{"class": kind.Class}
	if kind.Layer == "boundary" && attr > 0 {
		props["admin_level"] = int64(attr)
	}
	if name != "" {
		if kind.Layer == "housenumber" {
			props["housenumber"] = name
		} else {
			props["name"] = name
		}
	}
	return props
}

// project maps world coordinates into the tile's extent coordinates.
func project(g orb.Geometry, ox, oy, scale float64) orb.Geometry {
	pt := func(p orb.Point) orb.Point {
		return orb.Point{(p[0]*scale - ox) * extent, (p[1]*scale - oy) * extent}
	}
	ring := func(r orb.Ring) orb.Ring {
		out := make(orb.Ring, len(r))
		for i, p := range r {
			out[i] = pt(p)
		}
		return out
	}
	line := func(l orb.LineString) orb.LineString {
		out := make(orb.LineString, len(l))
		for i, p := range l {
			out[i] = pt(p)
		}
		return out
	}
	switch v := g.(type) {
	case orb.Point:
		return pt(v)
	case orb.LineString:
		return line(v)
	case orb.Polygon:
		out := make(orb.Polygon, len(v))
		for i, r := range v {
			out[i] = ring(r)
		}
		return out
	case orb.MultiPolygon:
		out := make(orb.MultiPolygon, len(v))
		for i, p := range v {
			pp := make(orb.Polygon, len(p))
			for k, r := range p {
				pp[k] = ring(r)
			}
			out[i] = pp
		}
		return out
	}
	return g
}

// dropDegenerate removes lines with fewer than two points and polygons that are
// too small or whose rings collapsed. It returns nil when nothing is left.
func dropDegenerate(g orb.Geometry) orb.Geometry {
	switch v := g.(type) {
	case orb.LineString:
		if len(v) < 2 {
			return nil
		}
		return v
	case orb.Polygon:
		if p := cleanPolygon(v); p != nil {
			return p
		}
		return nil
	case orb.MultiPolygon:
		var out orb.MultiPolygon
		for _, p := range v {
			if cp := cleanPolygon(p); cp != nil {
				out = append(out, cp)
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	}
	return g
}

func cleanPolygon(p orb.Polygon) orb.Polygon {
	if len(p) == 0 || len(p[0]) < 4 {
		return nil
	}
	if planar.Area(orb.Polygon{p[0]}) < minArea {
		return nil
	}
	var out orb.Polygon
	for _, r := range p {
		if len(r) >= 4 {
			out = append(out, r)
		}
	}
	return out
}
