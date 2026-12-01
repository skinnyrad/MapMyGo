package info

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"sort"
	"strings"

	_ "modernc.org/sqlite"

	"mapmygo/internal/mbtiles"
	"mapmygo/internal/progress"
	"mapmygo/internal/scan"
	"mapmygo/internal/source"
)

func mbtilesInfo(r *report, path string, all bool) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	dsn := url.URL{Scheme: "file", Path: abs, RawQuery: "mode=ro&immutable=1"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return err
	}
	defer db.Close()

	tables, err := sqliteTables(db)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if !tables["tiles"] {
		r.kv("Type", "SQLite database (not MBTiles: it has no tiles table)")
		names := make([]string, 0, len(tables))
		for t := range tables {
			names = append(names, t)
		}
		sort.Strings(names)
		r.kv("Tables", "%s", strings.Join(names, ", "))
		return nil
	}

	meta := map[string]string{}
	var metaErr error
	if tables["metadata"] {
		rows, err := db.Query("SELECT name, value FROM metadata")
		if err != nil {
			metaErr = err
		} else {
			for rows.Next() {
				var k string
				var v sql.NullString
				if metaErr = rows.Scan(&k, &v); metaErr != nil {
					break
				}
				meta[k] = v.String
			}
			rows.Close()
		}
	}
	format := meta["format"]
	r.kv("Type", "MBTiles, %s", tileFormat(format))

	r.section("Metadata")
	if metaErr != nil {
		r.line("unreadable: %v", metaErr)
	} else if len(meta) == 0 {
		r.line("none")
	}
	keys := make([]string, 0, len(meta))
	for k := range meta {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if k == "json" {
			r.line("%-14s %s", k+":", truncate(meta[k], 90))
			continue
		}
		r.line("%-14s %s", k+":", truncate(meta[k], 100))
	}

	// Tiles per zoom. The unique index makes the counts cheap; the sizes need the data.
	q := "SELECT zoom_level, COUNT(*) FROM tiles GROUP BY zoom_level ORDER BY zoom_level"
	if all {
		q = "SELECT zoom_level, COUNT(*), SUM(LENGTH(tile_data)), MAX(LENGTH(tile_data)) FROM tiles GROUP BY zoom_level ORDER BY zoom_level"
	}
	rows, err := db.Query(q)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	defer rows.Close()
	r.section("Tiles")
	var total, totalBytes int64
	for rows.Next() {
		var z int
		var n, sum, mx sql.NullInt64
		if all {
			err = rows.Scan(&z, &n, &sum, &mx)
		} else {
			err = rows.Scan(&z, &n)
		}
		if err != nil {
			return err
		}
		total += n.Int64
		totalBytes += sum.Int64
		side := int64(1) << z
		pct := 100 * float64(n.Int64) / float64(side*side)
		if all {
			r.line("zoom %-2d %12s tiles  %7.3g%% of the world  avg %s, max %s", z, commas(n.Int64), pct,
				humanBytes(sum.Int64/max(n.Int64, 1)), humanBytes(mx.Int64))
		} else {
			r.line("zoom %-2d %12s tiles  %7.3g%% of the world", z, commas(n.Int64), pct)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if total == 0 {
		r.line("no tiles")
	} else if all {
		r.line("total   %12s tiles, %s of tile data", commas(total), humanBytes(totalBytes))
	} else {
		r.line("total   %12s tiles", commas(total))
	}

	layersFromJSON(r, []byte(meta["json"]))

	if !all {
		if strings.EqualFold(format, "pbf") || format == "" {
			fmt.Fprintln(r.w, "\nUse --all to scan every tile for layers, feature counts and fields.")
		}
		return nil
	}
	if !strings.EqualFold(format, "pbf") && format != "" {
		return nil
	}
	return scanLayers(r, path, total)
}

// scanLayers decodes every tile and lists the layers, features and fields found.
func scanLayers(r *report, path string, total int64) error {
	db, err := mbtiles.Open(path)
	if err != nil {
		return err
	}
	defer db.Close()
	st := progress.Start("scanning tiles for layers", "tiles", total)
	defer st.Finish()
	schema, err := scan.Run(db, scan.Options{Progress: func(n int) { st.Set(int64(n)) }})
	if err != nil {
		return err
	}
	st.Finish()
	r.section("Layers (from scanning every tile)")
	if len(schema.Layers) == 0 {
		r.line("none")
	}
	for _, l := range schema.Layers {
		r.line("%s: %s features", l.Name, commas(int64(l.Features)))
		for _, f := range l.Fields {
			if f.TooMany {
				r.line("    %s (more than %d distinct values)", f.Name, scan.MaxValues)
				continue
			}
			vals := make([]string, 0, 6)
			for i, v := range f.Values {
				if i == 6 {
					vals = append(vals, fmt.Sprintf("+%d more", len(f.Values)-6))
					break
				}
				vals = append(vals, v.Display)
			}
			r.line("    %s: %s", f.Name, truncate(strings.Join(vals, ", "), 100))
		}
	}
	return nil
}

func sqliteTables(db *sql.DB) (map[string]bool, error) {
	rows, err := db.Query("SELECT name FROM sqlite_master WHERE type IN ('table', 'view')")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out[n] = true
	}
	return out, rows.Err()
}

func tileFormat(f string) string {
	switch strings.ToLower(f) {
	case "pbf":
		return "vector tiles (Mapbox Vector Tile)"
	case "png", "jpg", "jpeg", "webp":
		return strings.ToLower(f) + " raster tiles"
	case "":
		return "unknown tile format (no format in the metadata)"
	}
	return f + " tiles"
}

// layersFromJSON prints the vector layers listed in a tile file's metadata JSON.
func layersFromJSON(r *report, raw []byte) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return
	}
	var m struct {
		Layers []struct {
			ID     string            `json:"id"`
			Min    *int              `json:"minzoom"`
			Max    *int              `json:"maxzoom"`
			Fields map[string]string `json:"fields"`
		} `json:"vector_layers"`
	}
	if err := json.Unmarshal(raw, &m); err != nil || len(m.Layers) == 0 {
		return
	}
	r.section("Layers (declared in the metadata)")
	for _, l := range m.Layers {
		line := l.ID
		if l.Min != nil && l.Max != nil {
			line += fmt.Sprintf("  zoom %d-%d", *l.Min, *l.Max)
		}
		names := make([]string, 0, len(l.Fields))
		for n := range l.Fields {
			names = append(names, n)
		}
		sort.Strings(names)
		if len(names) > 12 {
			names = append(names[:12], fmt.Sprintf("+%d more", len(names)-12))
		}
		if len(names) > 0 {
			line += "  fields: " + strings.Join(names, ", ")
		}
		r.line("%s", line)
	}
}

func pmtilesInfo(r *report, path string, all bool) error {
	h, err := source.ReadPMTilesInfo(path)
	if err != nil {
		return err
	}
	r.kv("Type", "PMTiles v%d, %s", h.Version, h.TileType)
	r.kv("Zoom", "%d to %d", h.MinZoom, h.MaxZoom)
	r.kv("Bounds", "%s", bounds(h.Bounds))
	r.kv("Center", "%.5f, %.5f at zoom %d", h.Center[0], h.Center[1], h.CenterZoom)
	r.kv("Tiles", "%s addressed, %s distinct (%s directory entries)", commas(int64(h.AddressedTiles)), commas(int64(h.TileContents)), commas(int64(h.TileEntries)))
	r.kv("Tile data", "%s", humanBytes(int64(h.DataLength)))
	r.kv("Compression", "tiles %s, directories and metadata %s", h.TileCompression, h.InternalCompression)
	r.kv("Clustered", "%v", h.Clustered)

	r.section("Metadata")
	if h.MetadataErr != nil {
		r.line("unreadable: %v", h.MetadataErr)
		return nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(h.MetadataJSON, &m); err != nil || len(m) == 0 {
		r.line("none")
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if k == "vector_layers" || k == "tilestats" {
			continue
		}
		var s string
		if json.Unmarshal(m[k], &s) != nil {
			s = string(m[k])
		}
		r.line("%-14s %s", k+":", truncate(s, 100))
	}
	layersFromJSON(r, h.MetadataJSON)
	if all {
		fmt.Fprintln(r.w, "\nA full scan for layers and features is only available for MBTiles files.")
	}
	return nil
}
