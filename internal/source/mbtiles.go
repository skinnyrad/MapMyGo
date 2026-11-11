package source

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"

	_ "modernc.org/sqlite"
)

type MBTiles struct {
	db   *sql.DB
	meta Metadata
}

func openMBTiles(path string) (*MBTiles, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "file", Path: abs, RawQuery: "mode=ro&immutable=1"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	m := &MBTiles{db: db}
	if err := m.load(); err != nil {
		db.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return m, nil
}

func (m *MBTiles) load() error {
	rows, err := m.db.Query("SELECT name, value FROM metadata")
	if err != nil {
		return err
	}
	kv := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			rows.Close()
			return err
		}
		kv[k] = v
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	format, err := parseFormat(kv["format"])
	if err != nil {
		return err
	}

	var lo, hi sql.NullInt64
	if err := m.db.QueryRow("SELECT MIN(zoom_level), MAX(zoom_level) FROM tiles").Scan(&lo, &hi); err != nil {
		return err
	}
	minZoom, maxZoom := int(lo.Int64), int(hi.Int64)
	if v, ok := kv["minzoom"]; ok {
		if minZoom, err = strconv.Atoi(v); err != nil {
			return fmt.Errorf("minzoom: %w", err)
		}
	}
	if v, ok := kv["maxzoom"]; ok {
		if maxZoom, err = strconv.Atoi(v); err != nil {
			return fmt.Errorf("maxzoom: %w", err)
		}
	}

	bounds := [4]float64{-180, -85.0511, 180, 85.0511}
	if v, ok := kv["bounds"]; ok {
		if bounds, err = parseBounds(v); err != nil {
			return err
		}
	}

	jm, err := parseJSONMeta([]byte(kv["json"]))
	if err != nil {
		return err
	}

	name := kv["name"]
	if name == "" {
		name = jm.Name
	}
	attribution := kv["attribution"]
	if attribution == "" {
		attribution = jm.Attribution
	}

	m.meta = Metadata{
		Name:         name,
		Format:       format,
		Bounds:       bounds,
		MinZoom:      minZoom,
		MaxZoom:      maxZoom,
		Attribution:  attribution,
		VectorLayers: jm.layerIDs(),
	}
	return nil
}

func (m *MBTiles) Metadata() Metadata {
	return m.meta
}

func (m *MBTiles) Get(z, x, y int) ([]byte, Encoding, error) {
	row := (1 << z) - 1 - y
	var data []byte
	err := m.db.QueryRow(
		"SELECT tile_data FROM tiles WHERE zoom_level = ? AND tile_column = ? AND tile_row = ?",
		z, x, row,
	).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, EncodingNone, ErrNotFound
	}
	if err != nil {
		return nil, EncodingNone, err
	}
	return data, detectEncoding(data), nil
}

func (m *MBTiles) Close() error {
	return m.db.Close()
}
