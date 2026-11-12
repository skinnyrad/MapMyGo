package osm

import (
	"math/bits"
	"sort"
	"sync"
)

// chunkIndex finds nodes in one chunk of a node file in constant time. A binary
// search over a chunk costs a couple of dozen reads that miss the CPU caches; a
// sweep makes hundreds of millions of lookups, so the search dominated its time.
//
// The index is a bitmap over the chunk's id range, with a rank for every 64 ids:
// the number of nodes in the chunk before that word. A node's position in the
// file is then the chunk's first record, plus the rank of its word, plus the set
// bits before its own. A lookup is one 16-byte read of the table (which holds
// the bits and the rank together, so they share a cache line) and one read of
// the node record.
type chunkIndex struct {
	lo, hi int64 // first and last id in the chunk
	first  int   // file record index of the chunk's first node
	table  []rankWord
}

type rankWord struct {
	bits uint64 // bit i is set when id lo + 64*w + i is in the chunk
	rank uint64 // nodes in the chunk before this word
}

// maxIndexBytes caps the table below whatever limit a caller passes. It is
// effectively unlimited; tests lower it to force the search fallback.
var maxIndexBytes = int64(1) << 62

// buildChunkIndex indexes records [a, b) of nf using several goroutines. A chunk
// whose ids are spread so thinly that the table would be larger than limit bytes
// (or than maxIndexBytes) gets no index, and the caller searches the file. A
// limit of 0 means only maxIndexBytes applies. The chunk's ids can be far apart
// (an extract holds a small share of all ids), so the table is range/4 bytes: for
// the 186 million nodes of a third of US South that is about 1.1 GB.
func buildChunkIndex(nf *nodeFile, a, b, workers int, limit int64) *chunkIndex {
	if limit <= 0 || limit > maxIndexBytes {
		limit = maxIndexBytes
	}
	lo, hi := nf.idAt(a), nf.idAt(b-1)
	words := int((hi-lo)>>6) + 1
	if int64(words)*16 > limit {
		return nil
	}
	c := &chunkIndex{lo: lo, hi: hi, first: a, table: make([]rankWord, words)}
	workers = max(1, min(workers, words))

	// firstAtWord returns the first record whose word is at least w.
	firstAtWord := func(w int) int {
		return a + sort.Search(b-a, func(i int) bool { return int((nf.idAt(a+i)-lo)>>6) >= w })
	}
	var wg sync.WaitGroup
	for k := 0; k < workers; k++ {
		w0, w1 := k*words/workers, (k+1)*words/workers
		wg.Add(1)
		go func() {
			defer wg.Done()
			i0 := firstAtWord(w0)
			i1 := b
			if w1 < words {
				i1 = firstAtWord(w1)
			}
			// Words are filled in order. A word's rank is the number of records
			// before the first record at or after it, so empty words get the rank
			// of the next record.
			next := w0
			for i := i0; i < i1; i++ {
				off := nf.idAt(i) - lo
				w := int(off >> 6)
				for ; next <= w; next++ {
					c.table[next].rank = uint64(i - a)
				}
				c.table[w].bits |= 1 << (off & 63)
			}
			for ; next < w1; next++ {
				c.table[next].rank = uint64(i1 - a)
			}
		}()
	}
	wg.Wait()
	return c
}

// find returns the file record index of node id.
func (c *chunkIndex) find(id int64) (int, bool) {
	if id < c.lo || id > c.hi {
		return 0, false
	}
	off := id - c.lo
	e := c.table[off>>6]
	bit := uint64(1) << (off & 63)
	if e.bits&bit == 0 {
		return 0, false
	}
	return c.first + int(e.rank) + bits.OnesCount64(e.bits&(bit-1)), true
}
