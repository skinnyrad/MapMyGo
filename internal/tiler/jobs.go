package tiler

// Planning the tile stage's jobs.
//
// A job is a set of tiles and a list of the features that may touch them. Every
// tile belongs to exactly one job, so the jobs can run in any order on any
// worker. Two things decide how well the stage uses the machine:
//
//   - No job may be much bigger than the rest, or the stage ends with one worker
//     running it while the others sit idle. Heavy jobs are therefore split: a
//     root-zoom job (one whole zoom level over the region) is cut into parts by
//     tile area, weighted by how many features each tile holds, and a bucket is
//     split into its four quadrants, recursively, while it is still large.
//   - The big jobs must start first, so the stage never has a long job left to
//     start once the others are nearly done.
//
// Splitting never changes what is written. A split bucket keeps the pre-clip
// rectangle of the original bucket, so its features are clipped exactly as they
// would have been, and within a tile features stay in the order of their index.

import (
	"fmt"
	"math"
	"slices"

	"github.com/paulmach/orb"

	"mapmygo/internal/classify"
)

// rect is a block of tiles at one zoom: x in [x0, x1], y in [y0, y1].
type rect struct{ x0, x1, y0, y1 int }

func (r rect) width() int  { return r.x1 - r.x0 + 1 }
func (r rect) height() int { return r.y1 - r.y0 + 1 }

// intersect returns the tiles in both r and o. ok is false when there are none.
func (r rect) intersect(o rect) (rect, bool) {
	out := rect{max(r.x0, o.x0), min(r.x1, o.x1), max(r.y0, o.y0), min(r.y1, o.y1)}
	return out, out.x0 <= out.x1 && out.y0 <= out.y1
}

// at returns the same area as tiles at a deeper zoom, d levels down.
func (r rect) at(d int) rect {
	return rect{r.x0 << d, ((r.x1 + 1) << d) - 1, r.y0 << d, ((r.y1 + 1) << d) - 1}
}

// work is one job: the tiles in r (given at zoom rz), for zooms zlo to zhi, and
// the features that may touch them.
type work struct {
	desc     string
	rz       int
	r        rect
	zlo, zhi int
	list     []uint32
	clip     *orb.Bound // pre-clip rectangle, in world coordinates; nil for none
}

// cost estimates a job's size. Features times zooms is crude, but it only has to
// put the big jobs first and decide what to split.
func (w work) cost() int { return len(w.list) * (w.zhi - w.zlo + 1) }

// tilesAt returns the job's tiles at zoom z.
func (w work) tilesAt(z int) rect { return w.r.at(z - w.rz) }

// bucketClip is the rectangle a bucket's features are clipped to once, before
// its tiles are cut: the bucket plus a margin larger than any tile's buffer.
func bucketClip(bz, bx, by int) *orb.Bound {
	size := math.Ldexp(1, -bz)
	pad := size / 16 // a tile's buffer is at most 1/32 of the bucket
	return &orb.Bound{
		Min: orb.Point{float64(bx)*size - pad, float64(by)*size - pad},
		Max: orb.Point{float64(bx+1)*size + pad, float64(by+1)*size + pad},
	}
}

// earlyOut turns off the skipping of too-small polygons when false. Tests use it
// to check that skipping changes nothing.
var earlyOut = true

// boxMargin is how far, in world units, a feature's float32 box may differ from
// its true extent: float32 rounds to about 6e-8 at the top of the range.
const boxMargin = 2e-7

// wanted reports whether feature i can appear in a tile at zoom z. unit is the
// number of tile units in one world unit at that zoom (scale * extent). A polygon whose box is smaller than the minimum area for the zoom is not wanted: the
// area of a polygon after clipping and simplifying cannot exceed that of its
// box, and the encoder drops polygons under that area, so the tile would be the
// same without it, and cheaper.
func wanted(src Source, vis visibility, i uint32, z int, unit float64) bool {
	k := src.Kind(int(i))
	if vis.minZoom(src, i) > z {
		return false
	}
	if earlyOut && classify.Kinds[k].Geom == classify.Area {
		b := src.Box(int(i))
		m := boxMargin * unit
		w := float64(b[2]-b[0])*unit + 2*m
		h := float64(b[3]-b[1])*unit + 2*m
		if w*h < minAreaAt(z) {
			return false
		}
	}
	return true
}

// tileGroups holds, for the tiles of one zoom of one job, the features that
// touch each tile. start has one entry per tile plus one: tile t (numbered
// x-major, y fastest) has the features ids[start[t]:start[t+1]], in index order.
type tileGroups struct {
	r     rect
	start []int32
	ids   []uint32
}

// groupTiles lists the features of each tile of r at zoom z. It is a counting
// sort: the tile numbers are small and dense, so there is nothing to compare.
func groupTiles(src Source, z int, list []uint32, r rect, vis visibility) tileGroups {
	scale := math.Ldexp(1, z)
	unit := scale * extent
	maxIdx := int(scale) - 1
	h := r.height()
	n := r.width() * h
	start := make([]int32, n+1)

	each := func(visit func(t int, i uint32)) {
		for _, i := range list {
			if !wanted(src, vis, i, z, unit) {
				continue
			}
			tx0, tx1, ty0, ty1 := tileRange(src.Box(int(i)), z, maxIdx)
			tx0, tx1 = max(tx0, r.x0), min(tx1, r.x1)
			ty0, ty1 = max(ty0, r.y0), min(ty1, r.y1)
			for x := tx0; x <= tx1; x++ {
				base := (x - r.x0) * h
				for y := ty0; y <= ty1; y++ {
					visit(base+y-r.y0, i)
				}
			}
		}
	}
	each(func(t int, _ uint32) { start[t+1]++ })
	for t := 0; t < n; t++ {
		start[t+1] += start[t]
	}
	ids := make([]uint32, start[n])
	next := slices.Clone(start[:n])
	each(func(t int, i uint32) {
		ids[next[t]] = i
		next[t]++
	})
	return tileGroups{r: r, start: start, ids: ids}
}

// planJobs builds the job list, biggest first.
func planJobs(src Source, opts Options, rootList []uint32, buckets [][]uint32, bz, rootMax int) []work {
	workers := max(opts.Workers, 1)
	var jobs []work

	if len(rootList) > 0 {
		for z := max(opts.MinZoom, 0); z <= rootMax; z++ {
			jobs = append(jobs, planRootZoom(src, opts, rootList, z)...)
		}
	}

	side := 1 << bz
	bucketsOn := opts.MaxZoom >= max(opts.MinZoom, bz)
	limit := opts.SplitLimit
	if limit <= 0 && bucketsOn {
		// Split what would take more than a small share of the whole stage.
		total := 0
		for _, l := range buckets {
			total += len(l) * (opts.MaxZoom - max(opts.MinZoom, bz) + 1)
		}
		limit = max(total/(workers*16), 20000)
	}
	if bucketsOn {
		for bx := 0; bx < side; bx++ {
			for by := 0; by < side; by++ {
				if l := buckets[bx*side+by]; len(l) > 0 {
					jobs = append(jobs, planBucket(src, opts, l, bz, bx, by, limit)...)
				}
			}
		}
	}
	slices.SortStableFunc(jobs, func(a, b work) int { return b.cost() - a.cost() })
	return jobs
}

// planBucket returns the jobs for one bucket: one job for all its zooms when it
// is small, otherwise its own zoom and its four quadrants, each split in turn.
func planBucket(src Source, opts Options, list []uint32, bz, bx, by, limit int) []work {
	clip := bucketClip(bz, bx, by)
	var jobs []work
	var cell func(cz, cx, cy int, l []uint32)
	cell = func(cz, cx, cy int, l []uint32) {
		zlo := max(opts.MinZoom, cz)
		w := work{rz: cz, r: rect{cx, cx, cy, cy}, zlo: zlo, zhi: opts.MaxZoom, list: l, clip: clip}
		if w.cost() <= limit || cz >= opts.MaxZoom {
			w.desc = fmt.Sprintf("cell z%d (%d,%d) zooms %d-%d", cz, cx, cy, zlo, opts.MaxZoom)
			jobs = append(jobs, w)
			return
		}
		if cz >= opts.MinZoom { // the cell's own zoom, then the quadrants below it
			own := w
			own.zhi = cz
			own.desc = fmt.Sprintf("cell z%d (%d,%d) zoom %d", cz, cx, cy, cz)
			jobs = append(jobs, own)
		}
		var quad [4][]uint32
		for _, i := range l {
			tx0, tx1, ty0, ty1 := opts.featureTiles(src.Box(int(i)), cz+1)
			for dx := 0; dx < 2; dx++ {
				for dy := 0; dy < 2; dy++ {
					x, y := cx*2+dx, cy*2+dy
					if x >= tx0 && x <= tx1 && y >= ty0 && y <= ty1 {
						quad[dx*2+dy] = append(quad[dx*2+dy], i)
					}
				}
			}
		}
		for dx := 0; dx < 2; dx++ {
			for dy := 0; dy < 2; dy++ {
				if q := quad[dx*2+dy]; len(q) > 0 {
					cell(cz+1, cx*2+dx, cy*2+dy, q)
				}
			}
		}
	}
	cell(bz, bx, by, list)
	return jobs
}

// planRootZoom cuts one zoom of the root list into parts. The tiles that have
// features are weighted by how many each holds and divided, by repeatedly
// halving the biggest block along its longer side, until no part is much more
// than its share. There is no pre-clipping at these zooms, so the parts are
// independent however they are cut.
func planRootZoom(src Source, opts Options, list []uint32, z int) []work {
	scale := math.Ldexp(1, z)
	unit := scale * extent
	maxIdx := int(scale) - 1
	vis := opts.visibility()

	// The block of tiles that any wanted feature touches.
	bounds := rect{x0: maxIdx + 1, x1: -1, y0: maxIdx + 1, y1: -1}
	for _, i := range list {
		if !wanted(src, vis, i, z, unit) {
			continue
		}
		tx0, tx1, ty0, ty1 := opts.featureTiles(src.Box(int(i)), z)
		if tx1 < tx0 || ty1 < ty0 {
			continue
		}
		bounds.x0, bounds.x1 = min(bounds.x0, tx0), max(bounds.x1, tx1)
		bounds.y0, bounds.y1 = min(bounds.y0, ty0), max(bounds.y1, ty1)
	}
	if bounds.x1 < bounds.x0 {
		return nil
	}
	h := bounds.height()
	weights := make([]int32, bounds.width()*h)
	total := 0
	for _, i := range list {
		if !wanted(src, vis, i, z, unit) {
			continue
		}
		tx0, tx1, ty0, ty1 := opts.featureTiles(src.Box(int(i)), z)
		for x := tx0; x <= tx1; x++ {
			for y := ty0; y <= ty1; y++ {
				weights[(x-bounds.x0)*h+y-bounds.y0]++
				total++
			}
		}
	}

	target := opts.SplitLimit
	if target <= 0 {
		target = max(total/(max(opts.Workers, 1)*8), 50000)
	}
	sum := func(r rect) int {
		s := 0
		for x := r.x0; x <= r.x1; x++ {
			for y := r.y0; y <= r.y1; y++ {
				s += int(weights[(x-bounds.x0)*h+y-bounds.y0])
			}
		}
		return s
	}
	var leaves []rect
	var split func(r rect)
	split = func(r rect) {
		s := sum(r)
		if s == 0 {
			return
		}
		if s <= target || (r.width() == 1 && r.height() == 1) {
			leaves = append(leaves, r)
			return
		}
		cutX := r.width() >= r.height() && r.width() > 1 || r.height() == 1
		acc, half := 0, s/2
		if cutX {
			cut := r.x0
			for x := r.x0; x < r.x1; x++ {
				acc += sum(rect{x, x, r.y0, r.y1})
				cut = x
				if acc >= half {
					break
				}
			}
			split(rect{r.x0, cut, r.y0, r.y1})
			split(rect{cut + 1, r.x1, r.y0, r.y1})
			return
		}
		cut := r.y0
		for y := r.y0; y < r.y1; y++ {
			acc += sum(rect{r.x0, r.x1, y, y})
			cut = y
			if acc >= half {
				break
			}
		}
		split(rect{r.x0, r.x1, r.y0, cut})
		split(rect{r.x0, r.x1, cut + 1, r.y1})
	}
	split(bounds)

	// Give each part the features that touch it. A feature that spans parts goes
	// to each of them.
	owner := make([]int32, bounds.width()*h)
	for k, r := range leaves {
		for x := r.x0; x <= r.x1; x++ {
			for y := r.y0; y <= r.y1; y++ {
				owner[(x-bounds.x0)*h+y-bounds.y0] = int32(k + 1)
			}
		}
	}
	lists := make([][]uint32, len(leaves))
	var seen []int32
	for _, i := range list {
		if !wanted(src, vis, i, z, unit) {
			continue
		}
		tx0, tx1, ty0, ty1 := opts.featureTiles(src.Box(int(i)), z)
		seen = seen[:0]
		for x := tx0; x <= tx1; x++ {
			for y := ty0; y <= ty1; y++ {
				o := owner[(x-bounds.x0)*h+y-bounds.y0]
				if o != 0 && !slices.Contains(seen, o) {
					seen = append(seen, o)
					lists[o-1] = append(lists[o-1], i)
				}
			}
		}
	}
	jobs := make([]work, 0, len(leaves))
	for k, r := range leaves {
		jobs = append(jobs, work{
			desc: fmt.Sprintf("root zoom %d part %d/%d", z, k+1, len(leaves)),
			rz:   z, r: r, zlo: z, zhi: z, list: lists[k],
		})
	}
	return jobs
}
