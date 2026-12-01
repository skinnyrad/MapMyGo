package info

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mapmygo/internal/mbtiles"
)

func run(t *testing.T, path string, all bool) string {
	t.Helper()
	var b bytes.Buffer
	if err := Run(&b, path, all); err != nil {
		t.Fatalf("Run(%s): %v", path, err)
	}
	return b.String()
}

func write(t *testing.T, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func wantAll(t *testing.T, out string, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(out, s) {
			t.Errorf("output lacks %q:\n%s", s, out)
		}
	}
}

func TestMBTiles(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.mbtiles")
	db, err := mbtiles.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetMetadata(map[string]string{
		"name": "demo", "format": "pbf",
		"json": `{"vector_layers":[{"id":"water","minzoom":0,"maxzoom":5,"fields":{"class":"String"}}]}`,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Put([]mbtiles.Tile{{Z: 0, X: 0, Y: 0, Data: []byte("x")}, {Z: 1, X: 0, Y: 0, Data: []byte("y")}, {Z: 1, X: 1, Y: 0, Data: []byte("z")}}); err != nil {
		t.Fatal(err)
	}
	db.Close()
	out := run(t, p, false)
	wantAll(t, out, "MBTiles, vector tiles", "name:", "demo", "zoom 1", "total", "3 tiles", "water", "fields: class", "--all")
}

func TestNotMBTilesSQLite(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.db")
	db, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE people (name TEXT)"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	wantAll(t, run(t, p, false), "not MBTiles", "people")
}

func TestGeoJSON(t *testing.T) {
	p := write(t, "a.geojson", []byte(`{"type":"FeatureCollection","features":[
	 {"type":"Feature","geometry":{"type":"Point","coordinates":[1,2]},"properties":{"a":1}},
	 {"type":"Feature","geometry":{"type":"LineString","coordinates":[[0,0],[3,4]]},"properties":{"a":2,"b":"x"}}]}`))
	out := run(t, p, false)
	wantAll(t, out, "GeoJSON FeatureCollection", "Features:          2", "Point", "LineString", "0.00000, 0.00000, 3.00000, 4.00000")
}

func TestGeoJSONSampling(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"type":"FeatureCollection","features":[`)
	for i := 0; i < sampleFeatures+5; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`{"type":"Feature","geometry":{"type":"Point","coordinates":[1,2]},"properties":{}}`)
	}
	b.WriteString(`]}`)
	p := write(t, "big.geojson", []byte(b.String()))
	wantAll(t, run(t, p, false), "at least 1,000")
	wantAll(t, run(t, p, true), "Features:          1,005")
}

func TestUnknownFile(t *testing.T) {
	wantAll(t, run(t, write(t, "a.txt", []byte("hello\nworld")), false), "not a format mapmygo reads", "text", "hello")
	wantAll(t, run(t, write(t, "a.bin", []byte{0, 1, 2, 3, 0xff}), false), "binary data", "00 01 02 03 ff")
}

func TestZipWithoutShapefile(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("readme.txt")
	w.Write([]byte("hi"))
	zw.Close()
	wantAll(t, run(t, write(t, "a.zip", buf.Bytes()), false), "zip archive", "readme.txt")
}

// shp builds a minimal shapefile with one square polygon record.
func shp() []byte {
	rec := make([]byte, 44+4+16*5)
	le := binary.LittleEndian
	le.PutUint32(rec, 5)
	f := func(i int, v float64) { le.PutUint64(rec[i:], math.Float64bits(v)) }
	f(4, 0)
	f(12, 0)
	f(20, 10)
	f(28, 10)
	le.PutUint32(rec[36:], 1)
	le.PutUint32(rec[40:], 5)
	le.PutUint32(rec[44:], 0)
	pts := [][2]float64{{0, 0}, {0, 10}, {10, 10}, {10, 0}, {0, 0}}
	for i, p := range pts {
		f(48+16*i, p[0])
		f(56+16*i, p[1])
	}
	out := make([]byte, 100)
	binary.BigEndian.PutUint32(out, 9994)
	le.PutUint32(out[28:], 1000)
	le.PutUint32(out[32:], 5)
	g := func(i int, v float64) { le.PutUint64(out[i:], math.Float64bits(v)) }
	g(36, 0)
	g(44, 0)
	g(52, 10)
	g(60, 10)
	hdr := make([]byte, 8)
	binary.BigEndian.PutUint32(hdr, 1)
	binary.BigEndian.PutUint32(hdr[4:], uint32(len(rec)/2))
	out = append(out, hdr...)
	out = append(out, rec...)
	binary.BigEndian.PutUint32(out[24:], uint32(len(out)/2))
	return out
}

func TestShapefile(t *testing.T) {
	p := write(t, "water.shp", shp())
	out := run(t, p, false)
	wantAll(t, out, "Shapefile (Polygon)", "degrees", "Records:           1", "0.00000, 0.00000, 10.00000, 10.00000")
	wantAll(t, run(t, p, true), "polygon rings: 1, points: 5")
}

func TestShapefileInZip(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("d/water.shp")
	w.Write(shp())
	zw.Close()
	p := write(t, "water.zip", buf.Bytes())
	wantAll(t, run(t, p, false), "d/water.shp", "Records:           not counted")
	wantAll(t, run(t, p, true), "Records:           1")
}

func TestPBFHeader(t *testing.T) {
	// A header blob with raw (uncompressed) data: writing program "x" and a bbox.
	zz := func(v int64) uint64 { return uint64(v<<1) ^ uint64(v>>63) }
	varint := func(v uint64) []byte { return binary.AppendUvarint(nil, v) }
	var bbox []byte
	for i, v := range []int64{-1_000_000_000, 2_000_000_000, 3_000_000_000, -4_000_000_000} {
		bbox = append(bbox, byte(i+1)<<3)
		bbox = append(bbox, varint(zz(v))...)
	}
	hb := append([]byte{0x0a}, varint(uint64(len(bbox)))...)
	hb = append(hb, bbox...)
	hb = append(hb, 0x82, 0x01, 1, 'x') // field 16: writingprogram
	blob := append([]byte{0x0a}, varint(uint64(len(hb)))...)
	blob = append(blob, hb...)
	bh := append([]byte{0x0a, 9}, []byte("OSMHeader")...)
	bh = append(bh, 0x18)
	bh = append(bh, varint(uint64(len(blob)))...)
	out := binary.BigEndian.AppendUint32(nil, uint32(len(bh)))
	out = append(out, bh...)
	out = append(out, blob...)
	p := write(t, "x.osm.pbf", out)
	wantAll(t, run(t, p, false), "OpenStreetMap PBF", "Written by:        x", "-1.00000, -4.00000, 2.00000, 3.00000", "0 data blocks")
}
