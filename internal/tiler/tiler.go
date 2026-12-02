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
	"time"

	"github.com/klauspost/compress/gzip"
	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/mvt"

	"mapmygo/internal/classify"
	"mapmygo/internal/progress"
)

// gzipLevel is the compression level of tiles.
const gzipLevel = 3

const (
	extent = mvt.DefaultExtent // 4096
	// buffer keeps geometry slightly outside each tile so lines and fills meet at the
	// edges: tilemaker's margin of a two hundredth of the tile, 20 units.
	buffer = extent / 200.0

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
	// AreaZoom is the zoom the size of polygon i gives it (see classify.AreaZoom),
	// or 0 when its kind has no area rule.
	AreaZoom(i int) int
	Name(i int) string // "" when the feature has no name
	// Extras is the classify.AppendExtras blob of names and attributes, or nil.
	Extras(i int) []byte
	Geom(i int) orb.Geometry // world coordinates; nil when unusable
}

// Options controls tile generation.
type Options struct {
	MinZoom, MaxZoom int
	Workers          int
	// KindEnabled and KindMinZoom are indexed like classify.Kinds.
	KindEnabled []bool
	KindMinZoom []int
	// KindFloor is the minimum zoom of each kind's layer, and KindArea the area
	// rule in force for each kind: NoArea, or its rule when its layer has the rule
	// switched on. Both are optional; without them the kind's zoom alone is used.
	KindFloor []int
	KindArea  []classify.AreaRule
	// StartStage is called once with the total work (feature-tile pairs) so the
	// caller can start a progress stage. It may be nil.
	StartStage func(total int64) *progress.Stage
	// Report, when set, receives a short account of how well the jobs were
	// balanced over the workers once the stage is done.
	Report io.Writer
	// Region, when set, limits the tiles of every zoom above RegionZoom to those
	// that touch it: a box in world coordinates (minX, minY, maxX, maxY). Zooms up
	// to RegionZoom are not limited, so a feature that covers the world, such as
	// the sea, is drawn everywhere at coarse zooms and only inside the region at
	// fine ones.
	Region     *[4]float64
	RegionZoom int
	// SplitLimit is the job size, as features times zooms, above which a job is
	// split into smaller ones. Zero chooses it from the amount of work and the
	// number of workers. Tests set it to force splitting.
	SplitLimit int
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

	vis := opts.visibility()
	eligible := make([]bool, src.Len())
	for i := range eligible {
		k := src.Kind(i)
		eligible[i] = int(k) < len(classify.Kinds) && opts.KindEnabled[k] && vis.minZoom(src, uint32(i)) <= opts.MaxZoom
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
		if opts.MinZoom < bz && vis.minZoom(src, uint32(i)) <= rootMax {
			rootList = append(rootList, uint32(i))
		}
		b := src.Box(i)
		x0, x1, y0, y1 := opts.featureTiles(b, bz)
		for bx := x0; bx <= x1; bx++ {
			for by := y0; by <= y1; by++ {
				buckets[bx*side+by] = append(buckets[bx*side+by], uint32(i))
			}
		}
	}

	jobs := planJobs(src, opts, rootList, buckets, bz, rootMax)

	var stage *progress.Stage
	if opts.StartStage != nil {
		stage = opts.StartStage(int64(len(jobs)))
	}
	var stats Stats
	var pairTotal atomic.Int64
	stageStart := time.Now()
	workers := make([]*worker, opts.Workers)
	for i := range workers {
		workers[i] = &worker{enc: newEncoder(), comp: newCompressor()}
		workers[i].enc.vis = vis
	}

	results := make(chan []Tile, opts.Workers*2)
	errCh := make(chan error, 1)
	jobCh := make(chan work)
	var wg sync.WaitGroup
	for _, w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobCh {
				began := time.Now()
				tiles, pairs, err := runJob(w, src, opts, j)
				w.jobs = append(w.jobs, jobRecord{
					desc:     j.desc,
					start:    began.Sub(stageStart),
					dur:      time.Since(began),
					features: len(j.list),
					pairs:    pairs,
					tiles:    len(tiles),
				})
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
	if opts.Report != nil {
		var recs []jobRecord
		for _, w := range workers {
			recs = append(recs, w.jobs...)
		}
		summarizeJobs(recs, opts.Workers, time.Since(stageStart)).report(opts.Report)
	}
	return stats, nil
}

// worker is the state one goroutine reuses across jobs.
type worker struct {
	enc  *encoder
	comp *compressor
	jobs []jobRecord // what this worker has finished, for the balance report
}

type errString string

func (e errString) Error() string { return string(e) }

// runJob encodes the tiles of one job. It also returns the number of
// feature-tile pairs it processed.
func runJob(w *worker, src Source, opts Options, j work) ([]Tile, int64, error) {
	var out []Tile
	var total int64
	enc, comp := w.enc, w.comp
	src = newGeomCache(src, j.clip)
	for z := j.zlo; z <= j.zhi; z++ {
		r := j.tilesAt(z)
		if lim, ok := opts.regionTiles(z); ok {
			if r, ok = r.intersect(lim); !ok {
				continue
			}
		}
		g := groupTiles(src, z, j.list, r, opts.visibility())
		total += int64(len(g.ids))
		h := g.r.height()
		for t := 0; t+1 < len(g.start); t++ {
			lo, hi := g.start[t], g.start[t+1]
			if lo == hi {
				continue
			}
			x, y := g.r.x0+t/h, g.r.y0+t%h
			raw := enc.encode(src, z, x, y, g.ids[lo:hi])
			if raw == nil {
				continue
			}
			data, err := comp.compress(raw)
			if err != nil {
				return nil, total, err
			}
			out = append(out, Tile{Z: z, X: x, Y: y, Data: data})
		}
	}
	return out, total, nil
}

// regionTiles returns the block of tiles at zoom z that the region allows. ok is
// false when z is not limited.
func (o Options) regionTiles(z int) (r rect, ok bool) {
	if o.Region == nil || z <= o.RegionZoom {
		return rect{}, false
	}
	b := [4]float32{float32(o.Region[0]), float32(o.Region[1]), float32(o.Region[2]), float32(o.Region[3])}
	x0, x1, y0, y1 := tileRange(b, z, 1<<z-1)
	return rect{x0, x1, y0, y1}, true
}

// featureTiles is tileRange limited to the region. The range is empty (x1 < x0
// or y1 < y0) when the box is outside it.
func (o Options) featureTiles(b [4]float32, z int) (x0, x1, y0, y1 int) {
	x0, x1, y0, y1 = tileRange(b, z, 1<<z-1)
	if lim, ok := o.regionTiles(z); ok {
		x0, x1, y0, y1 = max(x0, lim.x0), min(x1, lim.x1), max(y0, lim.y0), min(y1, lim.y1)
	}
	return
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
	// there is one per worker. Level 3 is the knee of the curve on real tiles
	// (measured): 10% smaller than the fastest level for about a third more time,
	// where level 6 is only 1.6% smaller again for twice the time.
	zw, _ := gzip.NewWriterLevel(io.Discard, gzipLevel)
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

// newGeomCache returns the cache for one job. clip is the rectangle to clip large
// features to once, or nil for a job (a whole zoom level of the region) that
// only caches.
func newGeomCache(src Source, clip *orb.Bound) *geomCache {
	c := &geomCache{Source: src, geoms: map[int]orb.Geometry{}}
	if clip != nil {
		c.clip = true
		c.box = *clip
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
