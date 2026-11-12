package osm

// A small, allocation-light reader for OSM PBF files. It exists because the
// general decoders build a tag map and a boxed value for every element and hand
// them to a single goroutine. Here every worker decodes whole blocks and
// reuses its buffers, and the results are merged in file order.
//
// PBF files are sorted by element type: nodes, then ways, then relations. The
// reader indexes the blocks once, then binary-searches that index so a pass that
// needs only relations reads only the relation blocks.

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"unsafe"

	"github.com/klauspost/compress/zlib"

	"mapmygo/internal/progress"
)

// Element types, in file order.
const (
	typeNode = iota
	typeWay
	typeRelation
)

// blockRef locates one OSMData blob. minType and maxType are filled in lazily
// by probe.
type blockRef struct {
	off  int64 // offset of the blob body
	size int   // length of the blob body
}

// pbfFile is an open PBF file with its block index.
type pbfFile struct {
	f      *os.File
	blocks []blockRef
}

const maxHeaderSize = 64 << 10
const maxBlobSize = 64 << 20

func openPBF(path string) (*pbfFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	p := &pbfFile{f: f}
	if err := p.index(); err != nil {
		f.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return p, nil
}

func (p *pbfFile) Close() error { return p.f.Close() }

// index records the position of every OSMData blob.
func (p *pbfFile) index() error {
	var off int64
	var lenBuf [4]byte
	hdr := make([]byte, 0, 256)
	for {
		if _, err := p.f.ReadAt(lenBuf[:], off); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		hl := int(binary.BigEndian.Uint32(lenBuf[:]))
		if hl <= 0 || hl > maxHeaderSize {
			return fmt.Errorf("invalid blob header size %d", hl)
		}
		if cap(hdr) < hl {
			hdr = make([]byte, hl)
		}
		hdr = hdr[:hl]
		if _, err := p.f.ReadAt(hdr, off+4); err != nil {
			return err
		}
		typ, size := parseBlobHeader(hdr)
		if size <= 0 || size > maxBlobSize {
			return fmt.Errorf("invalid blob size %d", size)
		}
		body := off + 4 + int64(hl)
		if typ == "OSMData" {
			p.blocks = append(p.blocks, blockRef{off: body, size: size})
		}
		off = body + int64(size)
	}
}

func parseBlobHeader(hdr []byte) (typ string, size int) {
	b := pbReader(hdr)
	for len(b) > 0 {
		var field, wt int
		var v uint64
		var val []byte
		var ok bool
		field, wt, v, val, b, ok = b.nextField()
		if !ok {
			return "", 0
		}
		switch {
		case field == 1 && wt == 2:
			typ = string(val)
		case field == 3 && wt == 0:
			size = int(v)
		}
	}
	return
}

// pbReader is a slice of protobuf wire data.
type pbReader []byte

// nextField reads one field and returns the rest of the data. wt is the wire
// type: 0 varint (v), 2 length-delimited (val). Other fixed-width wire types are
// skipped. ok is false for malformed data.
func (b pbReader) nextField() (field, wt int, v uint64, val []byte, rest pbReader, ok bool) {
	key, n := binary.Uvarint(b)
	if n <= 0 {
		return 0, 0, 0, nil, nil, false
	}
	b = b[n:]
	field, wt = int(key>>3), int(key&7)
	switch wt {
	case 0:
		v, n = binary.Uvarint(b)
		if n <= 0 {
			return 0, 0, 0, nil, nil, false
		}
		return field, wt, v, nil, b[n:], true
	case 1:
		if len(b) < 8 {
			return 0, 0, 0, nil, nil, false
		}
		return field, wt, 0, nil, b[8:], true
	case 2:
		l, n := binary.Uvarint(b)
		if n <= 0 || uint64(len(b)-n) < l {
			return 0, 0, 0, nil, nil, false
		}
		return field, wt, 0, b[n : n+int(l) : n+int(l)], b[n+int(l):], true
	case 5:
		if len(b) < 4 {
			return 0, 0, 0, nil, nil, false
		}
		return field, wt, 0, nil, b[4:], true
	}
	return 0, 0, 0, nil, nil, false
}

func zigzag(v uint64) int64 { return int64(v>>1) ^ -int64(v&1) }

// blockReader holds the reusable state for reading and inflating blocks.
type blockReader struct {
	raw  []byte
	out  []byte
	zr   io.ReadCloser
	zbuf bytes.Reader
}

// read returns the decompressed PrimitiveBlock at ref. The result is valid
// until the next call.
func (r *blockReader) read(f *os.File, ref blockRef) ([]byte, error) {
	if cap(r.raw) < ref.size {
		r.raw = make([]byte, ref.size)
	}
	r.raw = r.raw[:ref.size]
	if _, err := f.ReadAt(r.raw, ref.off); err != nil {
		return nil, err
	}
	var rawData, zlibData []byte
	rawSize := 0
	for b := pbReader(r.raw); len(b) > 0; {
		var field, wt int
		var v uint64
		var val []byte
		var ok bool
		field, wt, v, val, b, ok = b.nextField()
		if !ok {
			return nil, errors.New("corrupt blob")
		}
		switch {
		case field == 1 && wt == 2:
			rawData = val
		case field == 2 && wt == 0:
			rawSize = int(v)
		case field == 3 && wt == 2:
			zlibData = val
		case wt == 2 && field >= 4 && field <= 7:
			return nil, errors.New("unsupported blob compression")
		}
	}
	if rawData != nil {
		return rawData, nil
	}
	if zlibData == nil {
		return nil, errors.New("blob has no data")
	}
	if rawSize <= 0 || rawSize > maxBlobSize {
		return nil, fmt.Errorf("invalid blob raw size %d", rawSize)
	}
	if cap(r.out) < rawSize {
		r.out = make([]byte, rawSize)
	}
	r.out = r.out[:rawSize]
	r.zbuf.Reset(zlibData)
	if r.zr == nil {
		zr, err := zlib.NewReader(&r.zbuf)
		if err != nil {
			return nil, err
		}
		r.zr = zr
	} else if err := r.zr.(zlib.Resetter).Reset(&r.zbuf, nil); err != nil {
		return nil, err
	}
	if _, err := io.ReadFull(r.zr, r.out); err != nil {
		return nil, err
	}
	return r.out, nil
}

// group is one PrimitiveGroup: its element type and wire data.
type group struct {
	typ  int
	data []byte
}

// primBlock is a parsed PrimitiveBlock header: its string table and groups.
type primBlock struct {
	strs        []string
	groups      []group
	granularity int64
	latOffset   int64
	lonOffset   int64
}

// parse splits a PrimitiveBlock. Strings alias data, so they are valid only
// while data is; callers must copy anything they keep.
func (pb *primBlock) parse(data []byte) error {
	pb.strs = pb.strs[:0]
	pb.groups = pb.groups[:0]
	pb.granularity, pb.latOffset, pb.lonOffset = 100, 0, 0
	for b := pbReader(data); len(b) > 0; {
		var field, wt int
		var v uint64
		var val []byte
		var ok bool
		field, wt, v, val, b, ok = b.nextField()
		if !ok {
			return errors.New("corrupt block")
		}
		switch {
		case field == 1 && wt == 2:
			for s := pbReader(val); len(s) > 0; {
				var f2, w2 int
				var v2 []byte
				var ok2 bool
				f2, w2, _, v2, s, ok2 = s.nextField()
				if !ok2 {
					return errors.New("corrupt string table")
				}
				if f2 == 1 && w2 == 2 {
					pb.strs = append(pb.strs, bytesToString(v2))
				}
			}
		case field == 2 && wt == 2:
			pb.groups = append(pb.groups, group{typ: groupType(val), data: val})
		case field == 17 && wt == 0:
			pb.granularity = int64(v)
		case field == 19 && wt == 0:
			pb.latOffset = int64(v)
		case field == 20 && wt == 0:
			pb.lonOffset = int64(v)
		}
	}
	return nil
}

// groupType returns the element type a PrimitiveGroup holds, or -1.
func groupType(data []byte) int {
	for b := pbReader(data); len(b) > 0; {
		var field, wt int
		var ok bool
		field, wt, _, _, b, ok = b.nextField()
		if !ok {
			return -1
		}
		if wt != 2 {
			continue
		}
		switch field {
		case 1, 2:
			return typeNode
		case 3:
			return typeWay
		case 4:
			return typeRelation
		}
		return -1
	}
	return -1
}

func bytesToString(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	return unsafe.String(&b[0], len(b))
}

// probe returns the first and last element type found in block i.
func (p *pbfFile) probe(r *blockReader, i int) (minType, maxType int, err error) {
	data, err := r.read(p.f, p.blocks[i])
	if err != nil {
		return 0, 0, err
	}
	var pb primBlock
	if err := pb.parse(data); err != nil {
		return 0, 0, err
	}
	minType, maxType = typeRelation+1, -1
	for _, g := range pb.groups {
		if g.typ < 0 {
			continue
		}
		minType = min(minType, g.typ)
		maxType = max(maxType, g.typ)
	}
	if maxType < 0 { // an empty block: treat it as part of the nodes
		return typeNode, typeNode, nil
	}
	return minType, maxType, nil
}

// span is a half-open range of block indexes.
type span struct{ lo, hi int }

// spans returns the block ranges to read for each element type. Because the
// file is sorted by type, "first block whose last group is at least type t"
// and "first block whose first group is at least type t" are both monotone.
func (p *pbfFile) spans() (nodes, ways, rels span, err error) {
	var r blockReader
	n := len(p.blocks)
	var perr error
	firstWhere := func(pred func(minT, maxT int) bool) int {
		lo, hi := 0, n
		for lo < hi {
			mid := (lo + hi) / 2
			mn, mx, e := p.probe(&r, mid)
			if e != nil {
				perr = e
				return n
			}
			if pred(mn, mx) {
				hi = mid
			} else {
				lo = mid + 1
			}
		}
		return lo
	}
	nodeEnd := firstWhere(func(mn, _ int) bool { return mn >= typeWay })     // first block with no nodes
	wayStart := firstWhere(func(_, mx int) bool { return mx >= typeWay })    // first block with a way
	wayEnd := firstWhere(func(mn, _ int) bool { return mn >= typeRelation }) // first block with no ways
	relStart := firstWhere(func(_, mx int) bool { return mx >= typeRelation })
	if perr != nil {
		return span{}, span{}, span{}, perr
	}
	return span{0, nodeEnd}, span{wayStart, max(wayEnd, wayStart)}, span{relStart, n}, nil
}

// blockPipeline decodes blocks in [sp.lo, sp.hi) on several goroutines and calls
// merge for each result in block order. work runs concurrently; merge does not.
// st counts the bytes of blocks finished.
func blockPipeline[R any](p *pbfFile, sp span, workers int, st *progress.Stage,
	newWorker func() func(pb *primBlock) (R, error), merge func(R) error) error {
	n := sp.hi - sp.lo
	if n <= 0 {
		return nil
	}
	workers = max(1, min(workers, n))
	type result struct {
		r   R
		err error
	}
	slots := make([]chan result, n)
	for i := range slots {
		slots[i] = make(chan result, 1)
	}
	window := make(chan struct{}, workers*3) // bounds blocks in flight
	jobs := make(chan int)
	stop := make(chan struct{})
	var stopOnce sync.Once
	halt := func() { stopOnce.Do(func() { close(stop) }) }

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var br blockReader
			var pb primBlock
			work := newWorker()
			for i := range jobs {
				ref := p.blocks[sp.lo+i]
				var res result
				data, err := br.read(p.f, ref)
				if err == nil {
					if err = pb.parse(data); err == nil {
						res.r, err = work(&pb)
					}
				}
				res.err = err
				st.Add(int64(ref.size))
				slots[i] <- res
			}
		}()
	}
	go func() {
		defer close(jobs)
		for i := 0; i < n; i++ {
			select {
			case window <- struct{}{}:
			case <-stop:
				return
			}
			select {
			case jobs <- i:
			case <-stop:
				return
			}
		}
	}()

	var firstErr error
	for i := 0; i < n; i++ {
		res := <-slots[i]
		<-window
		if res.err != nil {
			firstErr = fmt.Errorf("block %d: %w", sp.lo+i, res.err)
		} else if err := merge(res.r); err != nil {
			firstErr = err
		}
		if firstErr != nil {
			halt()
			break
		}
	}
	wg.Wait()
	return firstErr
}
