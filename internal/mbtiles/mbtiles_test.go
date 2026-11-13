package mbtiles

import (
	"path/filepath"
	"testing"
)

func TestCreateBulkThenFinish(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bulk.mbtiles")
	db, err := CreateBulk(path)
	if err != nil {
		t.Fatal(err)
	}
	var tiles []Tile
	for x := 0; x < 50; x++ {
		for y := 0; y < 50; y++ {
			tiles = append(tiles, Tile{Z: 6, X: x, Y: y, Data: []byte{byte(x), byte(y)}})
		}
	}
	if err := db.Put(tiles); err != nil {
		t.Fatal(err)
	}
	if err := db.SetMetadata(map[string]string{"name": "x"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Finish(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopened as an ordinary file, the tiles are there, the index exists, and
	// Put replaces a tile instead of adding a second one.
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	data, ok, err := db.Get(6, 7, 9)
	if err != nil || !ok || len(data) != 2 || data[0] != 7 || data[1] != 9 {
		t.Fatalf("Get = %v, %v, %v", data, ok, err)
	}
	if err := db.Put([]Tile{{Z: 6, X: 7, Y: 9, Data: []byte{1, 2, 3}}}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.db.QueryRow("SELECT COUNT(*) FROM tiles WHERE zoom_level=6 AND tile_column=7").Scan(&n); err != nil || n != 50 {
		t.Fatalf("tiles in column 7 = %d (err %v), want 50: Put added a duplicate", n, err)
	}
	var idx int
	if err := db.db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='tile_index'").Scan(&idx); err != nil || idx != 1 {
		t.Fatalf("tile_index missing (count %d, err %v)", idx, err)
	}
}

func TestFinishReportsDuplicates(t *testing.T) {
	db, err := CreateBulk(filepath.Join(t.TempDir(), "dup.mbtiles"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Put([]Tile{{Z: 1, X: 0, Y: 0, Data: []byte{1}}, {Z: 1, X: 0, Y: 0, Data: []byte{2}}}); err != nil {
		t.Fatal(err)
	}
	if err := db.Finish(); err == nil {
		t.Fatal("expected Finish to fail on a duplicate tile")
	}
}

func TestNewFilesUseSmallPages(t *testing.T) {
	for name, mk := range map[string]func(string) (*DB, error){"create": Create, "bulk": CreateBulk} {
		db, err := mk(filepath.Join(t.TempDir(), name+".mbtiles"))
		if err != nil {
			t.Fatal(err)
		}
		var got int
		if err := db.db.QueryRow("PRAGMA page_size").Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != pageSize {
			t.Errorf("%s: page size %d, want %d", name, got, pageSize)
		}
		db.Close()
	}
}
