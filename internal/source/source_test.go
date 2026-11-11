package source

import (
	"bytes"
	"compress/gzip"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

const realPMTiles = "../../us-south-latest.pmtiles"

func TestZxyToID(t *testing.T) {
	cases := []struct {
		z, x, y int
		want    uint64
	}{
		{0, 0, 0, 0},
		{1, 0, 0, 1},
		{1, 0, 1, 2},
		{1, 1, 1, 3},
		{1, 1, 0, 4},
	}
	for _, c := range cases {
		if got := zxyToID(c.z, c.x, c.y); got != c.want {
			t.Errorf("zxyToID(%d,%d,%d) = %d, want %d", c.z, c.x, c.y, got, c.want)
		}
	}
}

func TestZxyToIDIsBijective(t *testing.T) {
	for z := 0; z <= 4; z++ {
		n := 1 << z
		seen := map[uint64]bool{}
		for x := 0; x < n; x++ {
			for y := 0; y < n; y++ {
				id := zxyToID(z, x, y)
				if seen[id] {
					t.Fatalf("duplicate id %d at z%d", id, z)
				}
				seen[id] = true
			}
		}
		base := uint64(0)
		for i := 0; i < z; i++ {
			base += 1 << (2 * i)
		}
		for id := base; id < base+uint64(n*n); id++ {
			if !seen[id] {
				t.Fatalf("id %d missing at z%d", id, z)
			}
		}
	}
}

// writeMBTiles creates an MBTiles file. Tiles are keyed by XYZ coordinates and
// stored with the TMS row flip, as the format requires.
func writeMBTiles(t *testing.T, path, format string, tiles map[[3]int][]byte) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	stmts := []string{
		"CREATE TABLE metadata (name TEXT, value TEXT)",
		"CREATE TABLE tiles (zoom_level INTEGER, tile_column INTEGER, tile_row INTEGER, tile_data BLOB)",
		"INSERT INTO metadata VALUES ('name', 'test')",
		"INSERT INTO metadata VALUES ('format', '" + format + "')",
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	for k, data := range tiles {
		z, x, y := k[0], k[1], k[2]
		row := (1 << z) - 1 - y
		if _, err := db.Exec("INSERT INTO tiles VALUES (?, ?, ?, ?)", z, x, row, data); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMBTilesFlipsY(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flip.mbtiles")
	writeMBTiles(t, path, "png", map[[3]int][]byte{{2, 1, 0}: []byte("top-left")})

	src, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()

	data, enc, err := src.Get(2, 1, 0)
	if err != nil {
		t.Fatalf("Get(2,1,0): %v", err)
	}
	if string(data) != "top-left" || enc != EncodingNone {
		t.Fatalf("Get(2,1,0) = %q, %v", data, enc)
	}
	if _, _, err := src.Get(2, 1, 3); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get(2,1,3) error = %v, want ErrNotFound", err)
	}
}

func TestMBTilesDetectsGzip(t *testing.T) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	zw.Write([]byte("mvt payload"))
	zw.Close()

	path := filepath.Join(t.TempDir(), "gz.mbtiles")
	writeMBTiles(t, path, "pbf", map[[3]int][]byte{{0, 0, 0}: buf.Bytes()})

	src, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()

	data, enc, err := src.Get(0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if enc != EncodingGzip {
		t.Fatalf("encoding = %v, want gzip", enc)
	}
	plain, err := Decompress(data, enc)
	if err != nil || string(plain) != "mvt payload" {
		t.Fatalf("Decompress = %q, %v", plain, err)
	}

	meta := src.Metadata()
	if meta.Format != FormatPBF || !meta.Format.IsVector() {
		t.Fatalf("format = %v, want pbf", meta.Format)
	}
	if meta.MinZoom != 0 || meta.MaxZoom != 0 {
		t.Fatalf("zoom = %d-%d, want 0-0", meta.MinZoom, meta.MaxZoom)
	}
}

func TestOpenRejectsUnknownFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "junk.mbtiles")
	if err := os.WriteFile(path, []byte("this is not a tile file"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil {
		t.Fatal("Open succeeded on a non-tile file")
	}
}

// TestPMTilesMatchesMBTiles copies every tile in the real PMTiles file into an
// MBTiles file and checks that both readers return identical results.
func TestPMTilesMatchesMBTiles(t *testing.T) {
	if _, err := os.Stat(realPMTiles); err != nil {
		t.Skip("real PMTiles file not present")
	}
	pm, err := Open(realPMTiles)
	if err != nil {
		t.Fatal(err)
	}
	defer pm.Close()

	const maxZ = 7
	tiles := map[[3]int][]byte{}
	found := map[[3]int]bool{}
	for z := 0; z <= maxZ; z++ {
		n := 1 << z
		for x := 0; x < n; x++ {
			for y := 0; y < n; y++ {
				data, _, err := pm.Get(z, x, y)
				if errors.Is(err, ErrNotFound) {
					continue
				}
				if err != nil {
					t.Fatalf("pmtiles Get(%d,%d,%d): %v", z, x, y, err)
				}
				tiles[[3]int{z, x, y}] = data
				found[[3]int{z, x, y}] = true
			}
		}
	}
	if len(tiles) == 0 {
		t.Fatal("no tiles found in PMTiles file")
	}

	path := filepath.Join(t.TempDir(), "copy.mbtiles")
	writeMBTiles(t, path, "pbf", tiles)
	mb, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer mb.Close()

	for z := 0; z <= maxZ; z++ {
		n := 1 << z
		for x := 0; x < n; x++ {
			for y := 0; y < n; y++ {
				key := [3]int{z, x, y}
				got, _, err := mb.Get(z, x, y)
				if !found[key] {
					if !errors.Is(err, ErrNotFound) {
						t.Fatalf("mbtiles %v: err = %v, want ErrNotFound", key, err)
					}
					continue
				}
				if err != nil {
					t.Fatalf("mbtiles %v: %v", key, err)
				}
				if !bytes.Equal(got, tiles[key]) {
					t.Fatalf("tile %v differs between readers", key)
				}
			}
		}
	}
}

func TestRealPMTilesHeader(t *testing.T) {
	if _, err := os.Stat(realPMTiles); err != nil {
		t.Skip("real PMTiles file not present")
	}
	src, err := Open(realPMTiles)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()

	p := src.(*PMTiles)
	var addressed uint64
	for _, e := range p.root {
		if e.runLength == 0 {
			leaf, err := p.leafDir(e)
			if err != nil {
				t.Fatal(err)
			}
			for _, le := range leaf {
				addressed += uint64(le.runLength)
			}
			continue
		}
		addressed += uint64(e.runLength)
	}
	// Addressed tile count recorded in the file header.
	const headerAddressed = 800424
	if addressed != headerAddressed {
		t.Fatalf("addressed tiles = %d, header says %d", addressed, headerAddressed)
	}

	meta := src.Metadata()
	if meta.Format != FormatPBF || meta.MaxZoom != 14 {
		t.Fatalf("metadata = %+v", meta)
	}
	if len(meta.VectorLayers) == 0 {
		t.Fatal("no vector layers in metadata")
	}
}
