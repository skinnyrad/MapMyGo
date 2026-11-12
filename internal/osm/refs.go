package osm

// Way node references.
//
// Each way keeps one 8-byte slot per node in the reference file. A slot is in
// one of two states:
//
//   - unresolved: the node id, as read from the PBF. The top bit is clear.
//   - resolved: the top bit is set, then the node's world x as float32 bits
//     (31 bits, the sign bit is always clear because x is in [0, 1]), then world
//     y as float32 bits (32 bits). A node that is not in the inputs resolves to
//     NaN coordinates.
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
	"encoding/binary"
	"math"
	"os"
	"sync"

	"github.com/paulmach/orb"

	"mapmygo/internal/feature"
	"mapmygo/internal/progress"
)

const refResolved = 1 << 63

// missingRef is the value stored for a node that is not in the inputs.
var missingRef = packRef(float32(math.NaN()), float32(math.NaN()))

// packRef returns the resolved slot for a world position. x is clamped to be
// non-negative so that its sign bit cannot collide with the resolved flag.
func packRef(x, y float32) uint64 {
	if x < 0 {
		x = 0
	}
	return refResolved | uint64(math.Float32bits(x)&0x7fffffff)<<32 | uint64(math.Float32bits(y))
}

// unpackRef returns the position in a slot. ok is false for an unresolved slot
// and for a node that is missing from the inputs.
func unpackRef(v uint64) (x, y float32, ok bool) {
	if v&refResolved == 0 {
		return 0, 0, false
	}
	x = math.Float32frombits(uint32(v>>32) & 0x7fffffff)
	y = math.Float32frombits(uint32(v))
	return x, y, x == x && y == y
}

// refFromNode converts a node position, in degrees * 1e7, to a resolved slot.
func refFromNode(lat, lon int32) uint64 {
	p := feature.LonLatToWorld(float64(lon)/1e7, float64(lat)/1e7)
	return packRef(float32(p[0]), float32(p[1]))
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
	// Drop what turned out not to be drawable, unless a multipolygon needs it.
	out := d.ways[:0]
	for _, w := range d.ways {
		if w.Kind != NoKind || w.Member {
			out = append(out, w)
		}
	}
	d.ways = out
	return nil
}

// measureWay computes a way's bounding box and checks that enough of its nodes
// exist for it to be drawn.
func (d *Data) measureWay(w *wayRec) {
	box := [4]float32{1e9, 1e9, -1e9, -1e9}
	valid := 0
	firstOK := false
	for k := uint64(0); k < uint64(w.RefCount); k++ {
		x, y, ok := unpackRef(d.slot(w.RefStart + k))
		if k == 0 {
			firstOK = ok
		}
		if !ok {
			continue
		}
		valid++
		box[0], box[1] = min(box[0], x), min(box[1], y)
		box[2], box[3] = max(box[2], x), max(box[3], y)
	}
	if valid == 0 {
		w.Kind = NoKind
		return
	}
	w.Box = box
	switch {
	case w.Area:
		// An area way is closed by id, so its last node is its first. If that node
		// is missing, the ring cannot be closed.
		if valid < 4 || !firstOK {
			w.Kind = NoKind
		}
	case w.Kind != NoKind && valid < 2:
		w.Kind = NoKind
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
			out = append(out, orb.Point{float64(x), float64(y)})
		}
	}
	return out
}
