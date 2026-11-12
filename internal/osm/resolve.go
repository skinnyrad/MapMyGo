package osm

import (
	"os"
	"runtime"
	"sync"

	"github.com/edsrzf/mmap-go"
	"github.com/paulmach/orb"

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

// BuildRelations assembles each multipolygon relation into a feature.
func (d *Data) BuildRelations(st *progress.Stage) error {
	results := make([][]memFeature, (len(d.rels)+chunkSize-1)/chunkSize)
	err := parallelChunks(len(d.rels), d.workers(), chunkSize, st, func(lo, hi int) {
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
