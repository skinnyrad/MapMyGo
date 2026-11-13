package osm

// Way node references.
//
// Each way keeps one 8-byte slot per node in the reference file. A slot is in
// one of two states:
//
//   - unresolved: the node id, as read from the PBF. The top bit is clear.
//   - resolved: the top bit is set, then the node's world x as a 31-bit fixed-point
//     fraction, then world y as a 32-bit one (see fixX). A node that is not in the
//     inputs resolves to the missingRef value.
//
// Resolving is a join between the references and the node files. When the node
// files fit comfortably in memory, the ways workers look each node up as they
// decode. When they do not, every lookup would be a random read somewhere in a
// file of many gigabytes, and the machine spends its time paging: a lookup costs a
// disk read instead of a memory read. Then the ids are stored as they are, and
// resolve sweeps the node files in memory-sized chunks instead: for each chunk,
// one sequential pass over all the references fills in those that fall inside it.
// Every read is sequential and nothing depends on the page cache holding a whole
// node file.
//
// The sweep reads and writes the reference file with explicit calls on large
// blocks, never through a memory mapping. Rewriting a few percent of the slots on
// every page of a multi-gigabyte mapping, nine times over in one process, took
// about ten times longer than doing the same with ReadAt and WriteAt: the kernel
// spent the time handling write faults and writing dirty pages back, with the
// processor and the disk mostly idle. The file is mapped, read-only, only after
// the sweep is done.

import (
	"cmp"
	"encoding/binary"
	"math"
	"os"
	"slices"
	"sync"

	"github.com/paulmach/orb"

	"mapmygo/internal/classify"
	"mapmygo/internal/feature"
	"mapmygo/internal/progress"
)

const refResolved = 1 << 63

// Positions are stored as fixed-point fractions of the world, not as floating
// point. A float32 has 24 bits of precision, so a world coordinate near 0.3 can
// only be told apart from its neighbours at about a metre here, and every vertex
// of every way was snapped to that grid before anything else happened: a
// building's corners moved by up to 0.75 m (0.34 m on average), which is two
// tile units at zoom 14. OSM keeps a hundredth of that. The fixed-point form
// keeps the position to about 2 cm in x and 1 cm in y, in the same eight bytes.
const (
	xBits  = 31
	yBits  = 32
	xScale = float64(uint64(1) << xBits) // x in [0, 1) maps to [0, 2^31)
	yScale = float64(uint64(1) << yBits) // y in [0, 1) maps to [0, 2^32)
	xMax   = 1<<xBits - 1                // the largest x value; all ones means missing
	yMax   = 1<<yBits - 1
)

// fixX and fixY convert a world coordinate to fixed point, clamped to the world.
// fixX never returns xMax, which is reserved to mark a missing node.
func fixX(x float64) uint32 {
	return uint32(min(uint64(math.Round(math.Min(math.Max(x, 0), 1)*xScale)), xMax-1))
}

func fixY(y float64) uint32 {
	return uint32(min(uint64(math.Round(math.Min(math.Max(y, 0), 1)*yScale)), yMax))
}

func unfixX(v uint32) float64 { return float64(v) / xScale }
func unfixY(v uint32) float64 { return float64(v) / yScale }

// missingRef is the value stored for a node that is not in the inputs.
const missingRef = refResolved | uint64(xMax)<<32 | yMax

// packRef returns the resolved slot for a world position.
func packRef(x, y float64) uint64 {
	return refResolved | uint64(fixX(x))<<32 | uint64(fixY(y))
}

// unpackRef returns the position in a slot. ok is false for an unresolved slot
// and for a node that is missing from the inputs.
func unpackRef(v uint64) (x, y float64, ok bool) {
	if v&refResolved == 0 {
		return 0, 0, false
	}
	xi := uint32(v>>32) & xMax
	if xi == xMax {
		return 0, 0, false
	}
	return unfixX(xi), unfixY(uint32(v)), true
}

// refFromNode converts a node position, in degrees * 1e7, to a resolved slot.
func refFromNode(lat, lon int32) uint64 {
	p := feature.LonLatToWorld(float64(lon)/1e7, float64(lat)/1e7)
	return packRef(p[0], p[1])
}

func (d *Data) slot(i uint64) uint64 {
	return binary.LittleEndian.Uint64(d.refMap[i*8:])
}

// SetMemoryBudget tells the reader how much memory it may use for node data. A
// node file that fits in half the budget is looked up directly while ways are
// read. A larger one is joined with the references in passes that each cover as
// many nodes as two fifths of the budget holds, with an index table of up to a
// fifth of the budget. Each pass reads and rewrites all the references, and the
// disk is what limits the sweep, so fewer, bigger passes are much faster.
// References bigger than a quarter of the budget are put in location order before
// drawing (see reorder.go), since the page cache cannot hold them.
func (d *Data) SetMemoryBudget(bytes int64) {
	d.nodeCache = bytes / 2
	d.sweepNodes = int(max(bytes*2/5/nodeRecSize, 1<<20))
	d.indexLimit = max(bytes/5, 256<<20)
	d.reorderMin = bytes / 4
}

// evenChunk returns the size of the chunks to cut n items into: the fewest
// chunks of at most max items, made equal so that none is a stub.
func evenChunk(n, max int) int {
	if n <= 0 || max <= 0 {
		return max
	}
	passes := (n + max - 1) / max
	return (n + passes - 1) / passes
}

// Resolve finishes the way references: it looks up any node ids that were not
// resolved while reading, then computes each way's box and drops the ways that
// cannot be drawn. start begins a progress stage.
func (d *Data) Resolve(start func(name, unit string, total int64) *progress.Stage) error {
	if d.refs.n > 0 && !d.inline {
		if err := d.sweep(start); err != nil {
			return err
		}
	}
	// The references are final now, so they are only read from here on.
	if err := d.mapRefs(); err != nil {
		return err
	}
	// measureWay finds the centre of each way that has labels, so the records must
	// be in way order to be found.
	byID := func(a, b labelRec) int { return cmp.Compare(a.ID, b.ID) }
	if !slices.IsSortedFunc(d.labels, byID) {
		slices.SortStableFunc(d.labels, byID)
	}
	st := start("measuring ways", "ways", int64(len(d.ways)))
	defer st.Finish()
	err := parallelChunks(len(d.ways), d.workers(), wayChunk, st, func(lo, hi int) {
		for i := lo; i < hi; i++ {
			d.measureWay(&d.ways[i])
		}
	})
	if err != nil {
		return err
	}
	// Drop what turned out not to be drawable, unless a multipolygon or a label needs it.
	out := d.ways[:0]
	for _, w := range d.ways {
		if w.Kind != NoKind || w.isMember() || w.hasLabel() {
			out = append(out, w)
		}
	}
	d.ways = out
	d.second = d.second[:0]
	for i := range d.ways {
		if d.ways[i].Kind2 != NoKind {
			d.second = append(d.second, uint32(i))
		}
	}
	return nil
}

// measureWay computes a way's bounding box and checks that enough of its nodes
// exist for it to be drawn.
func (d *Data) measureWay(w *wayRec) {
	minX, minY, maxX, maxY := 2.0, 2.0, -1.0, -1.0
	valid := 0
	firstOK := false
	// The area is wanted only of a drawable area whose kind has the area rule. It
	// is summed as the points go by, the shoelace way, so no points are kept.
	wantArea := w.isArea() && w.Kind != NoKind && classify.Kinds[w.Kind].Area != classify.NoArea
	var fx, fy, px, py, twice float64
	// The centre of a way with labels: of its polygon by area, else the mean of its
	// points, summed around the first point as the points go by.
	wantCentre := w.hasLabel()
	var ox, oy, prx, pry, a2, cx, cy, sx, sy float64
	for k := uint64(0); k < uint64(w.RefCount); k++ {
		x, y, ok := unpackRef(d.slot(w.RefStart + k))
		if k == 0 {
			firstOK = ok
		}
		if !ok {
			continue
		}
		if valid == 0 {
			fx, fy = x, y
		} else if wantArea {
			twice += px*y - x*py
		}
		if wantCentre {
			if valid == 0 {
				ox, oy = x, y
			}
			rx, ry := x-ox, y-oy
			sx += rx
			sy += ry
			if valid > 0 {
				cross := prx*ry - rx*pry
				a2 += cross
				cx += (prx + rx) * cross
				cy += (pry + ry) * cross
			}
			prx, pry = rx, ry
		}
		px, py = x, y
		valid++
		minX, minY = min(minX, x), min(minY, y)
		maxX, maxY = max(maxX, x), max(maxY, y)
	}
	if wantCentre && valid > 0 {
		var X, Y float64
		closed := valid >= 4 && prx == 0 && pry == 0 // the last point is the first
		if closed && a2 != 0 {
			X, Y = ox+cx/(3*a2), oy+cy/(3*a2)
		} else {
			X, Y = ox+sx/float64(valid), oy+sy/float64(valid)
		}
		d.setLabelCentre(w, X, Y)
	}
	if valid == 0 {
		w.Kind, w.Kind2 = NoKind, NoKind
		return
	}
	w.Box = [4]float32{float32(minX), float32(minY), float32(maxX), float32(maxY)}
	// A polygon is closed by id, so its last node is its first: if that node is
	// missing the ring cannot be closed. A line needs two points.
	usable := func(k uint8) bool {
		switch {
		case k == NoKind:
			return false
		case classify.Kinds[k].Geom == classify.Area:
			return valid >= 4 && firstOK
		case classify.Kinds[k].Geom == classify.Line:
			return valid >= 2
		}
		return true
	}
	if !usable(w.Kind) {
		w.Kind = NoKind
	}
	if !usable(w.Kind2) {
		w.Kind2 = NoKind
	}
	var area float64
	if wantArea && valid >= 4 && firstOK {
		twice += px*fy - fx*py // close the ring
		area = math.Abs(twice) / 2
	}
	if hasAreaRule(w.Kind) {
		w.AreaZoom = classify.AreaZoom(classify.Kinds[w.Kind].Area, area)
	}
	if hasAreaRule(w.Kind2) {
		w.AreaZoom2 = classify.AreaZoom(classify.Kinds[w.Kind2].Area, area)
	}
	if w.Kind == NoKind && w.Kind2 != NoKind { // the first kind was unusable: the second is the way's kind
		w.Kind, w.AreaZoom, w.Kind2, w.AreaZoom2 = w.Kind2, w.AreaZoom2, NoKind, 0
		w.flags &^= flagArea
		if classify.Kinds[w.Kind].Geom == classify.Area {
			w.flags |= flagArea
		}
	}
}

// hasAreaRule reports whether a polygon of the kind gets a zoom from its size.
func hasAreaRule(k uint8) bool {
	return k != NoKind && classify.Kinds[k].Geom == classify.Area && classify.Kinds[k].Area != classify.NoArea
}

// setLabelCentre records the centre of a way in each of its label records.
func (d *Data) setLabelCentre(w *wayRec, x, y float64) {
	i, _ := slices.BinarySearchFunc(d.labels, w.ID, func(l labelRec, id int64) int { return cmp.Compare(l.ID, id) })
	for ; i < len(d.labels) && d.labels[i].ID == w.ID; i++ {
		if l := &d.labels[i]; l.Extra == w.Extra {
			l.X, l.Y, l.Ok = fixX(x), fixY(y), true
		}
	}
}

// sweep resolves every reference by joining it with the node files one chunk at
// a time. Later inputs take precedence over earlier ones, so they go first and a
// reference that is already resolved is left alone.
func (d *Data) sweep(start func(name, unit string, total int64) *progress.Stage) error {
	var totalNodes int64
	for _, nf := range d.nodes.files {
		totalNodes += int64(nf.n)
	}
	st := start("resolving node references", "nodes", totalNodes)
	defer st.Finish()

	f, err := os.OpenFile(tempPath(d.Dir, "refs.bin"), os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()

	maxChunk := d.sweepNodes
	if maxChunk <= 0 {
		maxChunk = 1 << 22
	}
	for fi := len(d.nodes.files) - 1; fi >= 0; fi-- {
		nf := d.nodes.files[fi]
		chunk := evenChunk(nf.n, maxChunk)
		for a := 0; a < nf.n; a += chunk {
			b := min(a+chunk, nf.n)
			if err := d.sweepChunk(f, nf, a, b); err != nil {
				return err
			}
			st.Add(int64(b - a))
		}
	}
	return nil
}

// refPiece is the number of references one worker reads, resolves and writes
// back at a time: 8 MB. It is a variable so that tests can use small blocks.
var refPiece = int64(1 << 20)

// sweepChunk fills in every unresolved reference in f whose node is in records
// [a, b) of the node file.
func (d *Data) sweepChunk(f *os.File, nf *nodeFile, a, b int) error {
	lo, hi := nf.idAt(a), nf.idAt(b-1)
	// Building the index also reads the chunk from disk, in order, so the lookups
	// that follow are served from memory.
	limit := d.indexLimit
	if limit <= 0 {
		limit = 768 << 20
	}
	ci := buildChunkIndex(nf, a, b, d.workers(), limit)
	find := nf.find
	if ci != nil {
		find = ci.find
	}
	total := int64(d.refs.n)

	var wg sync.WaitGroup
	var firstErr error
	var errOnce sync.Once
	fail := func(err error) { errOnce.Do(func() { firstErr = err }) }
	pieces := make(chan int64)
	for w := 0; w < d.workers(); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, refPiece*8)
			for first := range pieces {
				n := min(refPiece, total-first)
				blk := buf[:n*8]
				if _, err := f.ReadAt(blk, first*8); err != nil {
					fail(err)
					continue
				}
				changed := false
				for off := 0; off < len(blk); off += 8 {
					v := binary.LittleEndian.Uint64(blk[off:])
					if v&refResolved != 0 || int64(v) < lo || int64(v) > hi {
						continue
					}
					if idx, ok := find(int64(v)); ok {
						lat, lon := nf.coordsAt(idx)
						binary.LittleEndian.PutUint64(blk[off:], refFromNode(lat, lon))
						changed = true
					}
				}
				// Most blocks change, but a block with nothing in this chunk is
				// not written back.
				if changed {
					if _, err := f.WriteAt(blk, first*8); err != nil {
						fail(err)
					}
				}
			}
		}()
	}
	for first := int64(0); first < total; first += refPiece {
		pieces <- first
	}
	close(pieces)
	wg.Wait()
	return firstErr
}

// wayPoints returns the resolved points of a way, skipping missing nodes.
func (d *Data) wayPoints(start uint64, count uint32) []orb.Point {
	out := make([]orb.Point, 0, count)
	for k := uint64(0); k < uint64(count); k++ {
		if x, y, ok := unpackRef(d.slot(start + k)); ok {
			out = append(out, orb.Point{x, y})
		}
	}
	return out
}
