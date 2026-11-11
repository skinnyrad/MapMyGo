package osm

import (
	"encoding/binary"
	"math"
	"os"
	"runtime"
	"sync"

	"github.com/edsrzf/mmap-go"
	"github.com/paulmach/orb"

	"mapmygo/internal/feature"
	"mapmygo/internal/progress"
)

const chunkSize = 8192

// mapRefs maps the reference file read-write so that Resolve can overwrite each
// reference in place with its node index.
func (d *Data) mapRefs() error {
	size := d.refs.n * 8
	if size == 0 {
		return nil
	}
	f, err := os.OpenFile(tempPath(d.Dir, "refs.bin"), os.O_RDWR, 0)
	if err != nil {
		return err
	}
	m, err := mmap.Map(f, mmap.RDWR, 0)
	if err != nil {
		f.Close()
		return err
	}
	d.refMap = m
	return nil
}

// Resolve replaces each way's node IDs with the coordinates of those nodes,
// computes each way's bounding box, and drops ways that cannot be drawn. The
// coordinates are stored as world-coordinate float32 pairs, so drawing a
// feature needs no further lookups or trigonometry. A node missing from the
// inputs is stored as missingRef and skipped when the geometry is built.
func (d *Data) Resolve(st *progress.Stage) error {
	return parallelChunks(len(d.ways), d.workers(), st, func(lo, hi int) {
		for i := lo; i < hi; i++ {
			d.resolveWay(&d.ways[i])
		}
	})
}

func (d *Data) resolveWay(w *wayRec) {
	box := [4]float32{1e9, 1e9, -1e9, -1e9}
	var firstID, lastID int64
	valid := 0
	for k := uint64(0); k < uint64(w.RefCount); k++ {
		slot := d.refMap[(w.RefStart+k)*8:]
		id := int64(binary.LittleEndian.Uint64(slot))
		lat, lon, ok := d.nodes.lookup(id)
		if !ok {
			binary.LittleEndian.PutUint32(slot, missingRef)
			binary.LittleEndian.PutUint32(slot[4:], missingRef)
			continue
		}
		p := feature.LonLatToWorld(float64(lon)/1e7, float64(lat)/1e7)
		binary.LittleEndian.PutUint32(slot, math.Float32bits(float32(p[0])))
		binary.LittleEndian.PutUint32(slot[4:], math.Float32bits(float32(p[1])))
		if valid == 0 {
			firstID = id
		}
		lastID = id
		valid++
		box[0] = min(box[0], float32(p[0]))
		box[1] = min(box[1], float32(p[1]))
		box[2] = max(box[2], float32(p[0]))
		box[3] = max(box[3], float32(p[1]))
	}
	if valid == 0 {
		w.Kind = NoKind
		return
	}
	w.Box = box
	if w.Area {
		if valid < 4 || firstID != lastID {
			w.Kind = NoKind
		}
	} else if w.Kind != NoKind && valid < 2 {
		w.Kind = NoKind
	}
}

// BuildRelations assembles each multipolygon relation into a feature.
func (d *Data) BuildRelations(st *progress.Stage) error {
	results := make([][]memFeature, (len(d.rels)+chunkSize-1)/chunkSize)
	err := parallelChunks(len(d.rels), d.workers(), st, func(lo, hi int) {
		var out []memFeature
		for i := lo; i < hi; i++ {
			if f, ok := d.relationFeature(d.rels[i]); ok {
				out = append(out, f)
			}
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
	return nil
}

func (d *Data) relationFeature(r relRec) (memFeature, bool) {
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
		return memFeature{}, false
	}
	b := mp.Bound()
	box := [4]float32{float32(b.Min[0]), float32(b.Min[1]), float32(b.Max[0]), float32(b.Max[1])}
	return memFeature{Kind: r.Kind, Attr: r.Attr, Box: box, Geom: mp}, true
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
func parallelChunks(n, workers int, st *progress.Stage, fn func(lo, hi int)) error {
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
	for lo := 0; lo < n; lo += chunkSize {
		jobs <- [2]int{lo, min(lo+chunkSize, n)}
	}
	close(jobs)
	wg.Wait()
	return nil
}

// Close releases the memory maps and files.
func (d *Data) Close() error {
	var first error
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
