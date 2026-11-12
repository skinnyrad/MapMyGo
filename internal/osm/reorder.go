package osm

// Ordering the way references by location.
//
// References are written in the order the ways come in the PBF, which is the
// order of their ids. Ways created together are often near each other, but not
// reliably: in a bucket of the tile stage, which is a small square of the map,
// the ways that matter are scattered through the file, perhaps one in five
// hundred. Reading one then costs a whole page, 16 KB, for about 90 bytes, and
// when the file is larger than the page cache nearly every read is a disk read.
// A thread that waits on one holds its processor, so the cores sit idle. With a
// 5 GB file on a 16 GB machine that cost the tile stage more than half its time.
//
// Reorder rewrites the reference file so that ways close on the map are close in
// the file: each way is keyed by the Morton code of its box centre, which keeps
// every square of the quadtree contiguous, and the file is rewritten in key
// order. Only the storage moves. d.ways keeps its order, so a feature keeps its
// index, tiles list their features in the same order, and nothing written
// changes; each way just gets a new RefStart.
//
// The file is too big to sort in memory, so it is sorted by distribution: one
// pass deals the ways out to partition files by key range, then each partition,
// small enough to sort in memory, is sorted and written at its place in the new
// file. All the I/O is sequential.

import (
	"encoding/binary"
	"fmt"
	"os"
	"slices"
	"sort"
	"sync"

	"mapmygo/internal/progress"
)

// Tunables, variables so that tests can shrink them.
var (
	reorderPartBytes    = int64(40 << 20) // aim for partitions about this big
	reorderMaxParts     = 128             // limit on open partition files
	reorderPass2Workers = 4               // partitions sorted at once; bounds memory
	reorderChunk        = 1 << 16         // ways one pass-1 worker deals out at a time
	reorderWriteBuf     = 4 << 20         // size of a pass-2 write
)

// mortonZoom is the zoom whose tile grid the keys are cells of: 2^14 cells per
// side, so a key has 28 bits.
const mortonZoom = 14

// spread inserts a zero bit above each of the low 14 bits of v.
func spread(v uint32) uint32 {
	v &= 0x3fff
	v = (v | v<<8) & 0x00ff00ff
	v = (v | v<<4) & 0x0f0f0f0f
	v = (v | v<<2) & 0x33333333
	v = (v | v<<1) & 0x55555555
	return v
}

// mortonKey returns the Morton code of the cell holding the centre of a box in
// world coordinates.
func mortonKey(box [4]float32) uint32 {
	const cells = 1 << mortonZoom
	cell := func(lo, hi float32) uint32 {
		c := int((float64(lo) + float64(hi)) / 2 * cells)
		return uint32(min(max(c, 0), cells-1))
	}
	return spread(cell(box[0], box[2])) | spread(cell(box[1], box[3]))<<1
}

// Reorder rewrites the reference file in location order, if it is big enough to
// need it. Call it after Resolve, once the boxes are known and the node files
// are gone, and before the references are read to draw.
func (d *Data) Reorder(start func(name, unit string, total int64) *progress.Stage) error {
	n := len(d.ways)
	var totalSlots uint64
	for i := range d.ways {
		totalSlots += uint64(d.ways[i].RefCount)
	}
	if n == 0 || totalSlots == 0 || int64(totalSlots)*8 <= d.reorderMin {
		return nil
	}
	st := start("ordering references by location", "ways", int64(2*n))
	defer st.Finish()

	// Key every way, then choose partition boundaries from the keys so that the
	// partitions are about the same size however unevenly the map is filled.
	keys := make([]uint32, n)
	if err := parallelChunks(n, d.workers(), wayChunk, nil, func(lo, hi int) {
		for i := lo; i < hi; i++ {
			keys[i] = mortonKey(d.ways[i].Box)
		}
	}); err != nil {
		return err
	}
	parts := d.reorderParts
	if parts <= 0 {
		parts = int((int64(totalSlots)*8 + reorderPartBytes - 1) / reorderPartBytes)
	}
	parts = min(max(parts, 1), reorderMaxParts)
	var splitters []uint32
	if parts > 1 {
		step := max(1, n/(parts*256))
		var sample []uint32
		for i := 0; i < n; i += step {
			sample = append(sample, keys[i])
		}
		slices.Sort(sample)
		for p := 1; p < parts; p++ {
			splitters = append(splitters, sample[p*len(sample)/parts])
		}
	}
	// A key goes to the partition after the last boundary that is at or below it.
	partOf := func(key uint32) int {
		return sort.Search(len(splitters), func(i int) bool { return splitters[i] > key })
	}
	part := make([]uint8, n)
	counts := make([]uint64, parts) // slots per partition
	var mu sync.Mutex
	if err := parallelChunks(n, d.workers(), wayChunk, nil, func(lo, hi int) {
		local := make([]uint64, parts)
		for i := lo; i < hi; i++ {
			p := partOf(keys[i])
			part[i] = uint8(p)
			local[p] += uint64(d.ways[i].RefCount)
		}
		mu.Lock()
		for p, c := range local {
			counts[p] += c
		}
		mu.Unlock()
	}); err != nil {
		return err
	}

	// Pass 1: deal every way's slots out to its partition file, in way order.
	files := make([]*os.File, parts)
	locks := make([]sync.Mutex, parts)
	partPath := func(p int) string { return tempPath(d.Dir, fmt.Sprintf("refpart-%03d.bin", p)) }
	for p := range files {
		f, err := os.Create(partPath(p))
		if err != nil {
			return err
		}
		files[p] = f
	}
	var firstErr error
	var errOnce sync.Once
	fail := func(err error) { errOnce.Do(func() { firstErr = err }) }
	bufPool := sync.Pool{New: func() any { b := make([][]byte, parts); return &b }}
	err := parallelChunks(n, d.workers(), reorderChunk, st, func(lo, hi int) {
		bp := bufPool.Get().(*[][]byte)
		bufs := *bp
		for i := lo; i < hi; i++ {
			w := &d.ways[i]
			b := bufs[part[i]]
			b = binary.LittleEndian.AppendUint32(b, uint32(i))
			b = binary.LittleEndian.AppendUint32(b, w.RefCount)
			b = append(b, d.refMap[w.RefStart*8:(w.RefStart+uint64(w.RefCount))*8]...)
			bufs[part[i]] = b
		}
		for p, b := range bufs {
			if len(b) == 0 {
				continue
			}
			locks[p].Lock()
			if _, err := files[p].Write(b); err != nil {
				fail(err)
			}
			locks[p].Unlock()
			bufs[p] = b[:0]
		}
		bufPool.Put(bp)
	})
	for _, f := range files {
		if cerr := f.Close(); cerr != nil {
			fail(cerr)
		}
	}
	if err != nil {
		return err
	}
	if firstErr != nil {
		return firstErr
	}
	part = nil

	// The old file is not needed any more. Remove it before the new one is
	// written so that the two are not on the disk together.
	if err := d.refMap.Unmap(); err != nil {
		return err
	}
	d.refMap = nil
	if err := os.Remove(tempPath(d.Dir, "refs.bin")); err != nil {
		return err
	}

	// Pass 2: sort each partition and write it where it belongs in the new file.
	newPath := tempPath(d.Dir, "refs-sorted.bin")
	out, err := os.Create(newPath)
	if err != nil {
		return err
	}
	starts := make([]uint64, parts+1) // slot where each partition begins
	for p := range counts {
		starts[p+1] = starts[p] + counts[p]
	}
	todo := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < min(reorderPass2Workers, d.workers(), parts); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var data []byte
			var recs []reorderRec
			obuf := make([]byte, 0, reorderWriteBuf+64<<10)
			for p := range todo {
				var err error
				data, err = readAllInto(partPath(p), data)
				if err != nil {
					fail(err)
					continue
				}
				recs = recs[:0]
				for pos := 0; pos < len(data); {
					idx := binary.LittleEndian.Uint32(data[pos:])
					cnt := int(binary.LittleEndian.Uint32(data[pos+4:]))
					recs = append(recs, reorderRec{key: keys[idx], idx: idx, off: pos + 8, n: cnt})
					pos += 8 + cnt*8
				}
				slices.SortFunc(recs, func(a, b reorderRec) int {
					if a.key != b.key {
						if a.key < b.key {
							return -1
						}
						return 1
					}
					if a.idx != b.idx {
						if a.idx < b.idx {
							return -1
						}
						return 1
					}
					return 0
				})
				slot := starts[p]
				at := int64(slot) * 8 // file offset of obuf's first byte
				obuf = obuf[:0]
				flush := func() {
					if len(obuf) == 0 {
						return
					}
					if _, err := out.WriteAt(obuf, at); err != nil {
						fail(err)
					}
					at += int64(len(obuf))
					obuf = obuf[:0]
				}
				for _, r := range recs {
					d.ways[r.idx].RefStart = slot
					slot += uint64(r.n)
					obuf = append(obuf, data[r.off:r.off+r.n*8]...)
					if len(obuf) >= reorderWriteBuf {
						flush()
					}
				}
				flush()
				if err := os.Remove(partPath(p)); err != nil {
					fail(err)
				}
				st.Add(int64(len(recs)))
			}
		}()
	}
	for p := 0; p < parts; p++ {
		todo <- p
	}
	close(todo)
	wg.Wait()
	if err := out.Close(); err != nil {
		fail(err)
	}
	if firstErr != nil {
		return firstErr
	}

	if err := os.Rename(newPath, tempPath(d.Dir, "refs.bin")); err != nil {
		return err
	}
	d.refs.n = totalSlots
	return d.mapRefs()
}

// reorderRec is one way's entry in a partition: where its slots are in the
// partition's data, and its key.
type reorderRec struct {
	key uint32
	idx uint32 // index in d.ways
	off int    // offset of the way's slots in the partition data
	n   int    // number of slots
}

// readAllInto reads a whole file into buf, growing it if needed.
func readAllInto(path string, buf []byte) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return buf, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return buf, err
	}
	size := int(fi.Size())
	if cap(buf) < size {
		buf = make([]byte, size)
	}
	buf = buf[:size]
	if _, err := f.ReadAt(buf, 0); err != nil && size > 0 {
		return buf, err
	}
	return buf, nil
}
