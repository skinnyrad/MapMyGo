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
				ci := buildChunkIndex(nf, a, b, workers, 0)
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
	if ci := buildChunkIndex(nf, 0, 1000, 4, 0); ci != nil {
		t.Fatal("expected no index for a range this sparse")
	}
	maxIndexBytes = old
	if ci := buildChunkIndex(nf, 0, 1000, 4, 64); ci != nil { // the same through the limit
		t.Fatal("expected no index when the limit is below the table size")
	}
	if ci := buildChunkIndex(nf, 0, 1000, 4, 1<<30); ci == nil {
		t.Fatal("expected an index when the limit is generous")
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
	ci := buildChunkIndex(nf, 0, n, 8, 0)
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
			buildChunkIndex(nf, 0, n, 8, 0)
		}
	})
}

func TestEvenChunk(t *testing.T) {
	for _, tc := range []struct{ n, max, want int }{
		{557_840_000, 214_000_000, 185_946_667}, // three equal passes, not 214M + 214M + a 130M stub
		{10, 4, 4},                              // three chunks of 4, 4, 2
		{12, 4, 4},                              // exactly three
		{9, 4, 3},                               // three chunks of 3, not 4, 4, 1
		{3, 4, 3},                               // fits in one
		{1, 4, 1},
	} {
		got := evenChunk(tc.n, tc.max)
		if got != tc.want {
			t.Errorf("evenChunk(%d, %d) = %d, want %d", tc.n, tc.max, got, tc.want)
		}
		// However it is cut, no chunk exceeds max and none is empty.
		passes := (tc.n + got - 1) / got
		if got > tc.max || passes*got < tc.n || (passes-1)*got >= tc.n {
			t.Errorf("evenChunk(%d, %d) = %d does not cover n in %d passes", tc.n, tc.max, got, passes)
		}
	}
}

func TestSetMemoryBudgetSizing(t *testing.T) {
	d := &Data{}
	d.SetMemoryBudget(8 << 30)
	// 8 GB: passes of up to ~214M nodes (3.4 GB of node records), an index of up
	// to 1.6 GB, and references reordered above 2 GB.
	if d.sweepNodes < 200_000_000 || d.sweepNodes > 230_000_000 {
		t.Errorf("sweepNodes = %d for an 8 GB budget", d.sweepNodes)
	}
	if d.indexLimit != (8<<30)/5 {
		t.Errorf("indexLimit = %d", d.indexLimit)
	}
	if d.reorderMin != 2<<30 {
		t.Errorf("reorderMin = %d", d.reorderMin)
	}
	// A tiny budget still gets a floor, so the sweep never works in absurd slivers.
	d.SetMemoryBudget(1 << 20)
	if d.sweepNodes < 1<<20 || d.indexLimit < 256<<20 {
		t.Errorf("tiny budget: sweepNodes = %d, indexLimit = %d", d.sweepNodes, d.indexLimit)
	}
}
