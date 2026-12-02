// Package mbtiles reads and writes MBTiles files for the conversion commands.
// Coordinates in this package are XYZ; the TMS row flip is handled here.
package mbtiles

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

// Tile is one tile with its XYZ coordinates. Data is stored as given.
type Tile struct {
	Z, X, Y int
	Data    []byte
}

// DB is an MBTiles file opened for reading and writing.
type DB struct {
	db *sql.DB
}

const schema = `
CREATE TABLE metadata (name TEXT, value TEXT);
CREATE UNIQUE INDEX metadata_index ON metadata (name);
CREATE TABLE tiles (zoom_level INTEGER, tile_column INTEGER, tile_row INTEGER, tile_data BLOB);
`

// tileIndex is created by Create with the tables, or by CreateBulk's Finish after
// the bulk load: maintaining it during millions of inserts in random order costs
// far more than building it once.
const tileIndex = `CREATE UNIQUE INDEX tile_index ON tiles (zoom_level, tile_column, tile_row);`

// pageSize is the SQLite page size of new files. A tile that does not fit in a leaf
// goes to a chain of overflow pages and wastes, on average, half a page, and a leaf
// wastes the end of its last page, so with ~800K tiles of ~4 KB the page size sets the
// size of the file: measured on the same tiles of us-south, 16 KB pages gave 4.05 GB,
// 4 KB 3.88 GB, 2 KB 3.76 GB, 1 KB 3.67 GB and 512 B 3.62 GB (the tiles are 3.48 GB).
// 1 KB keeps the trees shallow.
const pageSize = 1024

const pagePragma = "&_pragma=page_size(1024)"

func open(path string, mustExist bool, pragmas string) (*DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if mustExist {
		if _, err := os.Stat(abs); err != nil {
			return nil, err
		}
	}
	dsn := url.URL{Scheme: "file", Path: abs, RawQuery: "_pragma=busy_timeout(10000)&_pragma=synchronous(NORMAL)" + pragmas}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	// One connection keeps writes serialized and avoids SQLITE_BUSY between goroutines.
	db.SetMaxOpenConns(1)
	return &DB{db: db}, nil
}

// Open opens an existing MBTiles file for reading and writing.
func Open(path string) (*DB, error) {
	return open(path, true, "")
}

// Create makes a new MBTiles file that is ready for ordinary use, including
// Put's replace-on-conflict. It fails if the file already exists.
func Create(path string) (*DB, error) {
	return create(path, pagePragma, schema+tileIndex)
}

// CreateBulk makes a new MBTiles file for loading many tiles in one go, as the
// converter does. It is much faster than Create but gives up safety: the file
// has no journal and is not synced, so a crash leaves it unusable, and it has no
// tile index until Finish is called, so Put inserts without replacing. The
// pragmas apply to this connection only; files opened later behave as usual.
func CreateBulk(path string) (*DB, error) {
	return create(path, pagePragma+"&_pragma=journal_mode(OFF)&_pragma=synchronous(OFF)&_pragma=locking_mode(EXCLUSIVE)&_pragma=cache_size(-262144)", schema)
}

func create(path, pragmas, ddl string) (*DB, error) {
	if _, err := os.Stat(path); err == nil {
		return nil, fmt.Errorf("%s already exists", path)
	}
	d, err := open(path, false, pragmas)
	if err != nil {
		return nil, err
	}
	if _, err := d.db.Exec(ddl); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

// Finish builds the tile index of a file made by CreateBulk. Call it once, after
// the last tile is written. Tiles are inserted without the index, so a duplicate
// coordinate is reported here as an error rather than replaced.
func (d *DB) Finish() error {
	_, err := d.db.Exec(tileIndex)
	return err
}

func (d *DB) Close() error {
	return d.db.Close()
}

// Vacuum rewrites the file to reclaim space freed by deletes and replacements.
// It needs free disk space roughly equal to the file size while it runs.
func (d *DB) Vacuum() error {
	_, err := d.db.Exec("VACUUM")
	return err
}

// Metadata returns every metadata row.
func (d *DB) Metadata() (map[string]string, error) {
	rows, err := d.db.Query("SELECT name, value FROM metadata")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

// SetMetadata inserts or replaces the given metadata rows.
func (d *DB) SetMetadata(kv map[string]string) error {
	tx, err := d.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for k, v := range kv {
		if _, err := tx.Exec("INSERT OR REPLACE INTO metadata (name, value) VALUES (?, ?)", k, v); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ZoomRange returns the lowest and highest zoom levels that have tiles.
// ok is false when the file has no tiles.
func (d *DB) ZoomRange() (lo, hi int, ok bool, err error) {
	var l, h sql.NullInt64
	if err := d.db.QueryRow("SELECT MIN(zoom_level), MAX(zoom_level) FROM tiles").Scan(&l, &h); err != nil {
		return 0, 0, false, err
	}
	return int(l.Int64), int(h.Int64), l.Valid, nil
}

// Page returns up to limit tiles with zoom in [minZ, maxZ], after the given
// XYZ key. Pass after as nil to start from the beginning. Paging by key
// avoids holding a read cursor open while tiles are being written.
func (d *DB) Page(minZ, maxZ int, after *Tile, limit int) ([]Tile, error) {
	q := `SELECT zoom_level, tile_column, (1 << zoom_level) - 1 - tile_row, tile_data
	      FROM tiles WHERE zoom_level BETWEEN ? AND ?`
	args := []any{minZ, maxZ}
	if after != nil {
		row := (1 << after.Z) - 1 - after.Y
		q += ` AND (zoom_level > ? OR (zoom_level = ? AND (tile_column > ? OR (tile_column = ? AND tile_row > ?))))`
		args = append(args, after.Z, after.Z, after.X, after.X, row)
	}
	q += ` ORDER BY zoom_level, tile_column, tile_row LIMIT ?`
	args = append(args, limit)

	rows, err := d.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Tile
	for rows.Next() {
		var t Tile
		if err := rows.Scan(&t.Z, &t.X, &t.Y, &t.Data); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Put writes tiles in one transaction, replacing any existing tile at the same coordinates.
func (d *DB) Put(tiles []Tile) error {
	return d.write(func(tx *sql.Tx) error {
		stmt, err := tx.Prepare("INSERT OR REPLACE INTO tiles (zoom_level, tile_column, tile_row, tile_data) VALUES (?, ?, ?, ?)")
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, t := range tiles {
			if _, err := stmt.Exec(t.Z, t.X, (1<<t.Z)-1-t.Y, t.Data); err != nil {
				return err
			}
		}
		return nil
	})
}

// Delete removes tiles at the given XYZ coordinates in one transaction.
func (d *DB) Delete(tiles []Tile) error {
	return d.write(func(tx *sql.Tx) error {
		stmt, err := tx.Prepare("DELETE FROM tiles WHERE zoom_level = ? AND tile_column = ? AND tile_row = ?")
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, t := range tiles {
			if _, err := stmt.Exec(t.Z, t.X, (1<<t.Z)-1-t.Y); err != nil {
				return err
			}
		}
		return nil
	})
}

// Get returns one tile's data. ok is false when the tile is absent.
func (d *DB) Get(z, x, y int) (data []byte, ok bool, err error) {
	err = d.db.QueryRow("SELECT tile_data FROM tiles WHERE zoom_level = ? AND tile_column = ? AND tile_row = ?",
		z, x, (1<<z)-1-y).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

// GetMany looks up the data of each tile (only its coordinates are used). The
// results are in the order of tiles; ok[i] is false when tile i is absent. It
// is much faster than calling Get in a loop: one transaction, one prepared query.
func (d *DB) GetMany(tiles []Tile) (data [][]byte, ok []bool, err error) {
	data, ok = make([][]byte, len(tiles)), make([]bool, len(tiles))
	tx, err := d.db.Begin()
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare("SELECT tile_data FROM tiles WHERE zoom_level = ? AND tile_column = ? AND tile_row = ?")
	if err != nil {
		return nil, nil, err
	}
	defer stmt.Close()
	for i, t := range tiles {
		err := stmt.QueryRow(t.Z, t.X, (1<<t.Z)-1-t.Y).Scan(&data[i])
		switch {
		case err == nil:
			ok[i] = true
		case errors.Is(err, sql.ErrNoRows):
		default:
			return nil, nil, err
		}
	}
	return data, ok, nil
}

func (d *DB) write(fn func(*sql.Tx) error) error {
	tx, err := d.db.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}
