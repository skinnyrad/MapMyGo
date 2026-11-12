// Package tiler cuts features into vector tiles.
//
// The world is split into buckets, one per tile at the bucket zoom (9 at most).
// Each bucket holds the features that touch it, and buckets are processed in
// parallel. For each zoom from the bucket zoom up, a bucket lists which of its
// tiles each feature touches, sorts that list, and encodes one tile per group.
// Zooms below the bucket zoom have few tiles, and each is its own job. Finished tiles go to a single writer, so the
// database never sees concurrent writes.
package tiler

import (
	"bytes"
	"io"
	"math"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/klauspost/compress/gzip"
	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/mvt"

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

	// maxBucketZoom is the finest grid of jobs. Features are listed per bucket at
	// this zoom, and each bucket is one unit of parallel work for all finer zooms.
	// A fine grid keeps every core busy even for a small region.
	maxBucketZoom = 9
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
	bz := min(maxBucketZoom, opts.MaxZoom)
	side := 1 << bz
	var rootList []uint32
	rootMax := min(opts.MaxZoom, bz-1)
	buckets := make([][]uint32, side*side)
	for i := range eligible {
		if !eligible[i] {
			continue
		}
		k := src.Kind(i)
		if opts.MinZoom < bz && opts.KindMinZoom[k] <= rootMax {
			rootList = append(rootList, uint32(i))
		}
		b := src.Box(i)
		x0, x1, y0, y1 := tileRange(b, bz, side-1)
		for bx := x0; bx <= x1; bx++ {
			for by := y0; by <= y1; by++ {
				buckets[bx*side+by] = append(buckets[bx*side+by], uint32(i))
			}
		}
	}

	// A job is one zoom of the root list, or all zooms from the bucket zoom up
	// for one bucket. The biggest jobs go first so none is left running alone at the end.
	type work struct {
		root     bool
		zlo, zhi int
		bx, by   int
		list     []uint32
	}
	var jobs []work
	if len(rootList) > 0 {
		for z := max(opts.MinZoom, 0); z <= rootMax; z++ {
			jobs = append(jobs, work{root: true, zlo: z, zhi: z, list: rootList})
		}
	}
	for bx := 0; bx < side; bx++ {
		for by := 0; by < side; by++ {
			if l := buckets[bx*side+by]; len(l) > 0 && opts.MaxZoom >= max(opts.MinZoom, bz) {
				jobs = append(jobs, work{zlo: max(opts.MinZoom, bz), zhi: opts.MaxZoom, bx: bx, by: by, list: l})
			}
		}
	}
	cost := func(w work) int { return len(w.list) << (w.zhi - w.zlo) }
	slices.SortStableFunc(jobs, func(a, b work) int { return cost(b) - cost(a) })

	var stage *progress.Stage
	if opts.StartStage != nil {
		stage = opts.StartStage(int64(len(jobs)))
	}
	var stats Stats
	var pairTotal atomic.Int64

	results := make(chan []Tile, opts.Workers*2)
	errCh := make(chan error, 1)
	jobCh := make(chan work)
	var wg sync.WaitGroup
	for w := 0; w < opts.Workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := &worker{enc: newEncoder(), comp: newCompressor()}
			for j := range jobCh {
				tiles, pairs, err := runJob(w, src, opts, j.list, j.zlo, j.zhi, bz, j.bx, j.by, j.root)
				pairTotal.Add(pairs)
				if stage != nil {
					stage.Add(1)
				}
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
	stats.Pairs = pairTotal.Load()
	if stage != nil {
		stage.Finish()
	}
	return stats, nil
}

// worker is the state one goroutine reuses across jobs.
type worker struct {
	enc  *encoder
	comp *compressor
}

type errString string

func (e errString) Error() string { return string(e) }

// runJob encodes the tiles for one bucket (zooms zlo to zhi), or for one root
// zoom. It also returns the number of feature-tile pairs it processed.
func runJob(w *worker, src Source, opts Options, list []uint32, zlo, zhi, bz, bx, by int, root bool) ([]Tile, int64, error) {
	var out []Tile
	var total int64
	enc, comp := w.enc, w.comp
	src = newGeomCache(src, bz, bx, by, root)
	for z := zlo; z <= zhi; z++ {
		pairs := buildPairs(src, z, list, bz, bx, by, root, opts.KindMinZoom)
		total += int64(len(pairs))
		slices.SortFunc(pairs, func(a, b pair) int {
			switch {
			case a.key != b.key:
				if a.key < b.key {
					return -1
				}
				return 1
			case a.idx != b.idx: // a fixed feature order makes the output reproducible
				if a.idx < b.idx {
					return -1
				}
				return 1
			}
			return 0
		})
		idx := make([]uint32, 0, 64)
		for i := 0; i < len(pairs); {
			k := pairs[i].key
			j := i
			idx = idx[:0]
			for j < len(pairs) && pairs[j].key == k {
				idx = append(idx, pairs[j].idx)
				j++
			}
			var data []byte
			if raw := enc.encode(src, z, int(k>>32), int(k&0xffffffff), idx); raw != nil {
				var err error
				if data, err = comp.compress(raw); err != nil {
					return nil, total, err
				}
			}
			if data != nil {
				out = append(out, Tile{Z: z, X: int(k >> 32), Y: int(k & 0xffffffff), Data: data})
			}
			i = j
		}
	}
	return out, total, nil
}

// buildPairs lists every (tile, feature) pair at zoom z inside the bucket.
func buildPairs(src Source, z int, list []uint32, bz, bx, by int, root bool, kindMin []int) []pair {
	scale := math.Ldexp(1, z)
	x0, x1, y0, y1 := 0, int(scale)-1, 0, int(scale)-1
	if !root {
		sub := z - bz
		x0, x1 = bx<<sub, ((bx+1)<<sub)-1
		y0, y1 = by<<sub, ((by+1)<<sub)-1
	}
	// Count first so the slice is allocated once, at its final size.
	n := 0
	for _, i := range list {
		if kindMin[src.Kind(int(i))] > z {
			continue
		}
		tx0, tx1, ty0, ty1 := tileRange(src.Box(int(i)), z, int(scale)-1)
		tx0, tx1 = max(tx0, x0), min(tx1, x1)
		ty0, ty1 = max(ty0, y0), min(ty1, y1)
		if tx1 >= tx0 && ty1 >= ty0 {
			n += (tx1 - tx0 + 1) * (ty1 - ty0 + 1)
		}
	}
	pairs := make([]pair, 0, n)
	for _, i := range list {
		if kindMin[src.Kind(int(i))] > z {
			continue
		}
		tx0, tx1, ty0, ty1 := tileRange(src.Box(int(i)), z, int(scale)-1)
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

// compressor gzips tiles for one worker. It keeps one gzip writer and one output
// buffer, and remembers the compressed form of small tiles. Open water and other
// empty-looking areas produce thousands of identical small tiles, so most of
// them are served from this cache without compressing again.
type compressor struct {
	zw   *gzip.Writer
	buf  bytes.Buffer
	tiny map[string][]byte
}

const (
	tinyTileMax     = 2048 // tiles up to this many raw bytes are cached
	tinyTileEntries = 8192 // cached tiles per worker
)

func newCompressor() *compressor {
	// Creating a gzip writer allocates about a megabyte of compressor state, so
	// there is one per worker. The fastest level is used: tile encoding is
	// CPU-bound and its output is only slightly larger than the default level's.
	zw, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
	return &compressor{zw: zw, tiny: map[string][]byte{}}
}

// compress returns the gzip form of raw. The result is never modified, so tiles
// with the same content share one slice.
func (c *compressor) compress(raw []byte) ([]byte, error) {
	small := len(raw) <= tinyTileMax
	if small {
		if out, ok := c.tiny[string(raw)]; ok {
			return out, nil
		}
	}
	c.buf.Reset()
	c.zw.Reset(&c.buf)
	if _, err := c.zw.Write(raw); err != nil {
		return nil, err
	}
	if err := c.zw.Close(); err != nil {
		return nil, err
	}
	out := bytes.Clone(c.buf.Bytes())
	if small && len(c.tiny) < tinyTileEntries {
		c.tiny[string(raw)] = out
	}
	return out, nil
}

// maxCachedPoints bounds the geometry one job keeps in memory. Past it, features
// are read from the source on every use.
const maxCachedPoints = 4 << 20

// preclipMinPoints is the size from which a feature is clipped to its bucket
// once, instead of being clipped in full for every tile it touches.
const preclipMinPoints = 96

// geomCache wraps a Source for the length of one job. A feature appears in many
// tiles and at several zooms of the same bucket, so work that does not depend on
// the tile is done once per feature and kept:
//
//   - building the geometry from the source, which allocates;
//   - for large features, clipping it to the bucket. A coastline or a forest
//     outline can have thousands of points, but only a few lie inside a given
//     bucket, so clipping each tile from the bucket's piece costs a fraction of
//     clipping it from the whole outline. The bucket's rectangle is padded by
//     more than any tile's buffer, so tile results are the same region as when
//     clipped directly.
type geomCache struct {
	Source
	geoms  map[int]orb.Geometry
	points int

	clip       bool
	box        orb.Bound // the bucket's rectangle plus padding, in world coordinates
	bufA, bufB []orb.Point
	tmp        []orb.Point
	ends       []int
}

// newGeomCache returns the cache for one job. Root jobs cover whole zoom levels
// rather than one bucket, so they only cache.
func newGeomCache(src Source, bz, bx, by int, root bool) *geomCache {
	c := &geomCache{Source: src, geoms: map[int]orb.Geometry{}}
	if !root {
		size := math.Ldexp(1, -bz)
		pad := size / 16 // a tile's buffer is at most 1/32 of the bucket
		c.clip = true
		c.box = orb.Bound{
			Min: orb.Point{float64(bx)*size - pad, float64(by)*size - pad},
			Max: orb.Point{float64(bx+1)*size + pad, float64(by+1)*size + pad},
		}
	}
	return c
}

func (c *geomCache) Geom(i int) orb.Geometry {
	if g, ok := c.geoms[i]; ok {
		return g
	}
	g := c.Source.Geom(i)
	if g == nil {
		return nil
	}
	n := pointCount(g)
	if c.clip && n >= preclipMinPoints && !c.within(i) {
		g = c.preclip(g)
		n = 0
		if g != nil {
			n = pointCount(g)
		}
	}
	if c.points < maxCachedPoints {
		c.points += n
		c.geoms[i] = g
	}
	return g
}

// within reports whether feature i lies entirely inside the job's rectangle, in
// which case clipping would change nothing.
func (c *geomCache) within(i int) bool {
	b := c.Source.Box(i)
	return float64(b[0]) >= c.box.Min[0] && float64(b[2]) <= c.box.Max[0] &&
		float64(b[1]) >= c.box.Min[1] && float64(b[3]) <= c.box.Max[1]
}

// preclip clips g to the job's rectangle. It returns nil when nothing is left.
func (c *geomCache) preclip(g orb.Geometry) orb.Geometry {
	switch v := g.(type) {
	case orb.Polygon:
		if p := c.clipPolygon(v); p != nil {
			return p
		}
		return nil
	case orb.MultiPolygon:
		var out orb.MultiPolygon
		for _, poly := range v {
			if p := c.clipPolygon(poly); p != nil {
				out = append(out, p)
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	case orb.LineString:
		return c.clipLines([]orb.LineString{v})
	case orb.MultiLineString:
		ls := make([]orb.LineString, len(v))
		for i, l := range v {
			ls[i] = l
		}
		return c.clipLines(ls)
	}
	return g
}

// clipPolygon clips each ring. A polygon whose outer ring is clipped away is
// dropped; a clipped-away hole is simply omitted.
func (c *geomCache) clipPolygon(p orb.Polygon) orb.Polygon {
	var out orb.Polygon
	for k, ring := range p {
		var r []orb.Point
		r, c.bufA, c.bufB = clipRing(&c.box, ring, c.bufA, c.bufB)
		if r == nil {
			if k == 0 {
				return nil
			}
			continue
		}
		out = append(out, orb.Ring(slices.Clone(r)))
	}
	return out
}

func (c *geomCache) clipLines(in []orb.LineString) orb.Geometry {
	c.tmp, c.ends = c.tmp[:0], c.ends[:0]
	for _, l := range in {
		c.tmp, c.ends = clipLine(&c.box, l, c.tmp, c.ends)
	}
	var out orb.MultiLineString
	start := 0
	for _, end := range c.ends {
		out = append(out, orb.LineString(slices.Clone(c.tmp[start:end])))
		start = end
	}
	switch len(out) {
	case 0:
		return nil
	case 1:
		return out[0]
	}
	return out
}

func pointCount(g orb.Geometry) int {
	switch v := g.(type) {
	case orb.Point:
		return 1
	case orb.LineString:
		return len(v)
	case orb.Polygon:
		n := 0
		for _, r := range v {
			n += len(r)
		}
		return n
	case orb.MultiPolygon:
		n := 0
		for _, p := range v {
			n += pointCount(p)
		}
		return n
	case orb.MultiLineString:
		n := 0
		for _, l := range v {
			n += len(l)
		}
		return n
	}
	return 1
}
