package osm

import (
	"math/rand"
	"testing"
)

// sparseNodeFile writes n nodes whose ids have random gaps, like an extract's.
func sparseNodeFile(tb testing.TB, n int, maxGap int64, seed int64) (*nodeFile, []int64) {
	tb.Helper()
	r := rand.New(rand.NewSource(seed))
	w, err := newNodeWriter(tempPath(tb.TempDir(), "n.bin"))
	if err != nil {
		tb.Fatal(err)
	}
	ids := make([]int64, n)
	id := int64(1000)
	for i := range ids {
		id += 1 + r.Int63n(maxGap)
		ids[i] = id
		if err := w.add(id, int32(i), int32(-i)); err != nil {
			tb.Fatal(err)
		}
	}
	nf, err := w.close()
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { nf.close() })
	return nf, ids
}

func TestChunkIndexMatchesSearch(t *testing.T) {
	// Dense runs, big gaps (empty words), and a chunk edge in every kind of place.
	for _, gap := range []int64{1, 3, 40, 500} {
		nf, ids := sparseNodeFile(t, 5000, gap, gap)
		for _, workers := range []int{1, 3, 16} {
			for _, rng := range [][2]int{{0, 5000}, {0, 1}, {4999, 5000}, {17, 18}, {100, 1234}, {2500, 4999}, {63, 129}} {
				a, b := rng[0], rng[1]
				ci := buildChunkIndex(nf, a, b, workers)
				if ci == nil {
					t.Fatalf("gap %d: no index for [%d,%d)", gap, a, b)
				}
				// Every node in the chunk is found at its own position.
				for i := a; i < b; i++ {
					if got, ok := ci.find(ids[i]); !ok || got != i {
						t.Fatalf("gap %d workers %d chunk [%d,%d): find(%d) = %d, %v; want %d", gap, workers, a, b, ids[i], got, ok, i)
					}
				}
				// Ids that are not in the chunk are not found, whether or not they
				// are in the file: probe every id in and around the chunk's range.
				in := map[int64]bool{}
				for i := a; i < b; i++ {
					in[ids[i]] = true
				}
				for id := ids[a] - 70; id <= ids[b-1]+70; id++ {
					if _, ok := ci.find(id); ok != in[id] {
						t.Fatalf("gap %d workers %d chunk [%d,%d): find(%d) = %v, want %v", gap, workers, a, b, id, ok, in[id])
					}
				}
			}
		}
	}
}

func TestChunkIndexTooSparseFallsBack(t *testing.T) {
	nf, _ := sparseNodeFile(t, 1000, 1000, 1)
	old := maxIndexBytes
	defer func() { maxIndexBytes = old }()
	maxIndexBytes = 64 // far smaller than the table this range needs
	if ci := buildChunkIndex(nf, 0, 1000, 4); ci != nil {
		t.Fatal("expected no index for a range this sparse")
	}
}

func TestSweepWithoutIndexGivesSameResult(t *testing.T) {
	old := maxIndexBytes
	defer func() { maxIndexBytes = old }()
	maxIndexBytes = 1 // every chunk falls back to searching the file
	t.Run("sample", func(t *testing.T) { eachMode(t, testReadSampleFile) })
	t.Run("shared nodes", func(t *testing.T) { eachMode(t, testWaysUseNodesFromAnotherFile) })
}

// BenchmarkLookup compares finding nodes by searching the file with finding
// them through a chunk index. The file is sparse, like a real extract, and the
// ids are probed in random order, as a sweep sees them.
func BenchmarkLookup(b *testing.B) {
	const n = 8 << 20
	nf, ids := sparseNodeFile(b, n, 40, 7)
	r := rand.New(rand.NewSource(1))
	probe := make([]int64, 1<<20)
	for i := range probe {
		probe[i] = ids[r.Intn(n)]
	}
	b.Run("search", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, ok := nf.find(probe[i&(len(probe)-1)]); !ok {
				b.Fatal("missing")
			}
		}
	})
	ci := buildChunkIndex(nf, 0, n, 8)
	if ci == nil {
		b.Fatal("no index")
	}
	b.Run("index", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			if _, ok := ci.find(probe[i&(len(probe)-1)]); !ok {
				b.Fatal("missing")
			}
		}
	})
	b.Run("build", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			buildChunkIndex(nf, 0, n, 8)
		}
	})
}
