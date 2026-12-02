package osm

import (
	"cmp"
	"math"
	"os"
	"runtime"
	"slices"
	"sync"

	"github.com/edsrzf/mmap-go"
	"github.com/paulmach/orb"

	"mapmygo/internal/classify"
	"mapmygo/internal/progress"
)

// chunkSize is the number of relations one worker takes at a time. Assembling a
// relation can take a thousand times longer than another, so chunks are small.
const chunkSize = 32

// wayChunk is the number of ways one worker measures at a time.
const wayChunk = 8192

// mapRefs maps the reference file for reading. It is called once the references
// are final; see refs.go for what a reference holds and why the sweep that
// finalizes them does not use a mapping.
func (d *Data) mapRefs() error {
	if d.refs.n == 0 {
		return nil
	}
	f, err := os.Open(tempPath(d.Dir, "refs.bin"))
	if err != nil {
		return err
	}
	defer f.Close() // the mapping stays valid after the file is closed
	m, err := mmap.Map(f, mmap.RDONLY, 0)
	if err != nil {
		return err
	}
	d.refMap = m
	return nil
}

// BuildRelations assembles each multipolygon relation into a feature, and places
// the point features that belong to ways and relations at the centre of their
// polygon.
func (d *Data) BuildRelations(st *progress.Stage) error {
	results := make([][]memFeature, (len(d.rels)+chunkSize-1)/chunkSize)
	err := parallelChunks(len(d.rels), d.workers(), chunkSize, st, func(lo, hi int) {
		var out []memFeature
		for i := lo; i < hi; i++ {
			out = append(out, d.relationFeatures(d.rels[i])...)
		}
		results[lo/chunkSize] = out
	})
	if err != nil {
		return err
	}
	for _, r := range results {
		d.mem = append(d.mem, r...)
	}
	d.rels = nil
	d.placeLabels()
	return nil
}

// placeLabels turns the label records of ways into point features. Only ways
// that were kept are placed, and each way's polygon (or line) gives its centre.
func (d *Data) placeLabels() {
	d.placeBoundaries()
	labels := d.labels
	d.labels = nil
	for _, l := range labels {
		// measureWay set the centre; a record of another version of a way, or of a way
		// without nodes, has none.
		if l.Ok {
			d.points = append(d.points, pointFeature{X: l.X, Y: l.Y, Extra: l.Extra, Kind: l.Kind, Attr: l.Attr})
		}
	}
}

// placeBoundaries makes a line feature of every way that is an administrative
// boundary, with its level and whether it is disputed. A way read from several
// inputs, or in several relations, is one line, at its lowest level.
func (d *Data) placeBoundaries() {
	bounds := d.bounds
	d.bounds = nil
	if len(bounds) == 0 {
		return
	}
	slices.SortStableFunc(bounds, func(a, b boundaryRec) int {
		if c := cmp.Compare(a.ID, b.ID); c != 0 {
			return c
		}
		return cmp.Compare(a.Level, b.Level)
	})
	disputed := classify.DisputedExtras()
	for i := 0; i < len(bounds); i++ {
		if i > 0 && bounds[i].ID == bounds[i-1].ID {
			continue
		}
		b := bounds[i]
		wi, ok := d.wayIndex(b.ID)
		if !ok {
			continue
		}
		w := d.ways[wi]
		pts := d.wayPoints(w.RefStart, w.RefCount)
		if len(pts) < 2 {
			continue
		}
		bb := orb.LineString(pts).Bound()
		f := memFeature{
			Kind: classify.BoundaryKind(b.Level), Attr: b.Level,
			Box:  [4]float32{float32(bb.Min[0]), float32(bb.Min[1]), float32(bb.Max[0]), float32(bb.Max[1])},
			Geom: orb.LineString(pts),
		}
		if b.Disputed {
			f.Extras = disputed
		}
		d.mem = append(d.mem, f)
	}
}

// centroid returns the centre of a polygon ring, by area; of a line, the mean of
// its vertices. ok is false when there are no points.
func centroid(pts []orb.Point) (orb.Point, bool) {
	if len(pts) == 0 {
		return orb.Point{}, false
	}
	if len(pts) >= 4 && pts[0] == pts[len(pts)-1] {
		// Shoelace, around the first point to keep the numbers small.
		o := pts[0]
		var a, cx, cy float64
		for i := 0; i+1 < len(pts); i++ {
			x0, y0 := pts[i][0]-o[0], pts[i][1]-o[1]
			x1, y1 := pts[i+1][0]-o[0], pts[i+1][1]-o[1]
			cr := x0*y1 - x1*y0
			a += cr
			cx += (x0 + x1) * cr
			cy += (y0 + y1) * cr
		}
		if a != 0 {
			return orb.Point{o[0] + cx/(3*a), o[1] + cy/(3*a)}, true
		}
	}
	var sx, sy float64
	for _, p := range pts {
		sx += p[0]
		sy += p[1]
	}
	n := float64(len(pts))
	return orb.Point{sx / n, sy / n}, true
}

// relationFeatures assembles a relation: its own feature, if it has a kind, and
// its point features at the centre of its largest outer ring.
func (d *Data) relationFeatures(r relRec) []memFeature {
	var outers, inners [][]orb.Point
	for _, id := range r.Outer {
		if seg := d.memberPoints(id); len(seg) >= 2 {
			outers = append(outers, seg)
		}
	}
	for _, id := range r.Inner {
		if seg := d.memberPoints(id); len(seg) >= 2 {
			inners = append(inners, seg)
		}
	}
	mp := assemble(outers, inners)
	if len(mp) == 0 {
		return nil
	}
	var out []memFeature
	if r.Kind != NoKind {
		b := mp.Bound()
		box := [4]float32{float32(b.Min[0]), float32(b.Min[1]), float32(b.Max[0]), float32(b.Max[1])}
		area := multiPolygonArea(mp)
		out = append(out, memFeature{
			Kind: r.Kind, Attr: r.Attr, Extras: r.Extras, Box: box, Geom: mp,
			AreaZoom: classify.AreaZoom(classify.Kinds[r.Kind].Area, area),
		})
		for _, m := range r.More { // the same polygon again, as its other kinds
			out = append(out, memFeature{
				Kind: m.Kind, Attr: m.Attr, Extras: r.Extras, Box: box, Geom: mp,
				AreaZoom: classify.AreaZoom(classify.Kinds[m.Kind].Area, area),
			})
		}
	}
	if len(r.Labels) > 0 {
		big := mp[0][0]
		for _, poly := range mp[1:] {
			if ringArea(poly[0]) > ringArea(big) {
				big = poly[0]
			}
		}
		if c, ok := centroid(big); ok {
			for _, m := range r.Labels {
				out = append(out, memFeature{
					Kind: m.Kind, Attr: m.Attr, Extras: r.Extras,
					Box:  [4]float32{float32(c[0]), float32(c[1]), float32(c[0]), float32(c[1])},
					Geom: c,
				})
			}
		}
	}
	return out
}

// multiPolygonArea returns the area of a multipolygon in world units squared: its
// outer rings minus its holes.
func multiPolygonArea(mp orb.MultiPolygon) float64 {
	var total float64
	for _, poly := range mp {
		for i, ring := range poly {
			a := ringArea(ring)
			if i == 0 {
				total += a
			} else {
				total -= a
			}
		}
	}
	return max(total, 0)
}

// ringArea is the absolute area of a ring, by the shoelace formula.
func ringArea(r orb.Ring) float64 {
	if len(r) < 3 {
		return 0
	}
	var sum float64
	for i := range r {
		j := (i + 1) % len(r)
		sum += r[i][0]*r[j][1] - r[j][0]*r[i][1]
	}
	return math.Abs(sum) / 2
}

func (d *Data) memberPoints(id int64) []orb.Point {
	i, ok := d.wayIndex(id)
	if !ok {
		return nil
	}
	w := d.ways[i]
	return d.wayPoints(w.RefStart, w.RefCount)
}

func (d *Data) workers() int {
	if d.Workers > 0 {
		return d.Workers
	}
	return runtime.NumCPU()
}

// parallelChunks runs fn over [0, n) in chunks on several goroutines and
// reports each finished chunk to st.
func parallelChunks(n, workers, chunk int, st *progress.Stage, fn func(lo, hi int)) error {
	if n == 0 {
		return nil
	}
	if workers < 1 {
		workers = 1
	}
	jobs := make(chan [2]int)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				fn(j[0], j[1])
				st.Add(int64(j[1] - j[0]))
			}
		}()
	}
	for lo := 0; lo < n; lo += chunk {
		jobs <- [2]int{lo, min(lo+chunk, n)}
	}
	close(jobs)
	wg.Wait()
	return nil
}

// Close releases the memory maps and files.
func (d *Data) Close() error {
	var first error
	// A background extraction that was never used must finish before its
	// directory is removed.
	for _, p := range d.oceanPrep {
		<-p.done
	}
	if d.refMap != nil {
		if err := d.refMap.Unmap(); err != nil && first == nil {
			first = err
		}
	}
	if err := d.nodes.close(); err != nil && first == nil {
		first = err
	}
	return first
}
