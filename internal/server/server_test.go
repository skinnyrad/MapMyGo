package server

import (
	"bytes"
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"image/png"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/mvt"
	"github.com/paulmach/orb/geojson"

	"mapmygo/internal/render"
	"mapmygo/internal/source"
	"mapmygo/internal/style"

	_ "modernc.org/sqlite"
)

var rasterPNG = []byte("fake-png-bytes")

type fixtureTile struct {
	z, x, y int
	data    []byte
}

func writeFixture(t *testing.T, format string, tiles []fixtureTile) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fixture.mbtiles")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, s := range []string{
		"CREATE TABLE metadata (name TEXT, value TEXT)",
		"CREATE TABLE tiles (zoom_level INTEGER, tile_column INTEGER, tile_row INTEGER, tile_data BLOB)",
		"INSERT INTO metadata VALUES ('name', 'fixture')",
		"INSERT INTO metadata VALUES ('format', '" + format + "')",
		"INSERT INTO metadata VALUES ('attribution', '© OpenStreetMap contributors')",
	} {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	for _, tile := range tiles {
		row := (1 << tile.z) - 1 - tile.y
		if _, err := db.Exec("INSERT INTO tiles VALUES (?, ?, ?, ?)", tile.z, tile.x, row, tile.data); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func gzipped(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	zw.Write(data)
	zw.Close()
	return buf.Bytes()
}

func sampleMVT(t *testing.T) []byte {
	t.Helper()
	road := geojson.NewFeature(orb.LineString{{0, 2048}, {4096, 2048}})
	road.Properties = geojson.Properties{"class": "motorway"}
	layers := mvt.NewLayers(map[string]*geojson.FeatureCollection{
		"transportation": {Features: []*geojson.Feature{road}},
	})
	data, err := mvt.Marshal(layers)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func newTestServer(t *testing.T, path string) (*httptest.Server, source.TileSource) {
	t.Helper()
	src, err := source.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { src.Close() })

	cfg := Config{Source: src, CacheBytes: 1 << 20, RenderWorkers: 2}
	if src.Metadata().Format.IsVector() {
		st, err := style.Default()
		if err != nil {
			t.Fatal(err)
		}
		cfg.Renderer = render.New(st, 256)
		cfg.StyleJSON = style.DefaultJSON()
	}
	srv, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Router())
	t.Cleanup(ts.Close)
	return ts, src
}

func get(t *testing.T, url string) *http.Response {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func TestRasterTiles(t *testing.T) {
	path := writeFixture(t, "png", []fixtureTile{
		{0, 0, 0, rasterPNG},
		{2, 1, 3, rasterPNG},
	})
	ts, _ := newTestServer(t, path)

	resp := get(t, ts.URL+"/tiles/0/0/0")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "image/png" {
		t.Errorf("content type = %q", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); cc == "" {
		t.Error("missing Cache-Control header")
	}

	if resp := get(t, ts.URL+"/tiles/0/0/0.png"); resp.StatusCode != http.StatusOK {
		t.Errorf("with .png suffix: status = %d", resp.StatusCode)
	}
	if resp := get(t, ts.URL+"/tiles/2/1/3"); resp.StatusCode != http.StatusOK {
		t.Errorf("tile stored at y=3: status = %d", resp.StatusCode)
	}
	if resp := get(t, ts.URL+"/tiles/2/1/0"); resp.StatusCode != http.StatusOK {
		t.Errorf("absent tile: status = %d, want 200 placeholder", resp.StatusCode)
	}
	if resp := get(t, ts.URL+"/tiles/1/0/0"); resp.StatusCode != http.StatusOK {
		t.Errorf("absent tile: status = %d, want 200 placeholder", resp.StatusCode)
	}
}

func TestBadCoordinates(t *testing.T) {
	path := writeFixture(t, "png", []fixtureTile{{0, 0, 0, rasterPNG}, {2, 0, 0, rasterPNG}})
	ts, _ := newTestServer(t, path)

	for _, url := range []string{
		"/tiles/0/1/0",  // x out of range at z0
		"/tiles/0/0/-1", // negative y
		"/tiles/31/0/0", // zoom above the limit
		"/tiles/a/0/0",  // not a number
	} {
		if resp := get(t, ts.URL+url); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", url, resp.StatusCode)
		}
	}
}

func TestVectorTilesRenderToPNG(t *testing.T) {
	path := writeFixture(t, "pbf", []fixtureTile{
		{3, 2, 5, gzipped(t, sampleMVT(t))},
	})
	ts, _ := newTestServer(t, path)

	for i := 0; i < 2; i++ { // second request is served from the cache
		resp := get(t, ts.URL+"/tiles/3/2/5.png")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d", resp.StatusCode)
		}
		if ct := resp.Header.Get("Content-Type"); ct != "image/png" {
			t.Fatalf("content type = %q", ct)
		}
		var buf bytes.Buffer
		buf.ReadFrom(resp.Body)
		img, err := png.Decode(&buf)
		if err != nil {
			t.Fatalf("response is not a PNG: %v", err)
		}
		if img.Bounds().Dx() != 256 {
			t.Fatalf("width = %d, want 256", img.Bounds().Dx())
		}
	}

	if resp := get(t, ts.URL+"/tiles/3/0/0"); resp.StatusCode != http.StatusOK {
		t.Errorf("absent vector tile: status = %d, want 200 placeholder", resp.StatusCode)
	}
}

func TestViewer(t *testing.T) {
	path := writeFixture(t, "pbf", []fixtureTile{{0, 0, 0, gzipped(t, sampleMVT(t))}})
	ts, _ := newTestServer(t, path)

	for _, tc := range []struct{ path, ctype string }{
		{"/", "text/html"},
		{"/static/leaflet/leaflet.js", "javascript"},
		{"/static/leaflet/leaflet.css", "text/css"},
	} {
		resp := get(t, ts.URL+tc.path)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s: status = %d", tc.path, resp.StatusCode)
		}
		if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, tc.ctype) {
			t.Errorf("%s: content-type = %q, want %q", tc.path, ct, tc.ctype)
		}
	}
}

func TestTileJSON(t *testing.T) {
	path := writeFixture(t, "pbf", []fixtureTile{{0, 0, 0, gzipped(t, sampleMVT(t))}})
	ts, _ := newTestServer(t, path)

	resp := get(t, ts.URL+"/tilejson.json")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var doc struct {
		TileJSON    string   `json:"tilejson"`
		Tiles       []string `json:"tiles"`
		MinZoom     int      `json:"minzoom"`
		MaxZoom     int      `json:"maxzoom"`
		Attribution string   `json:"attribution"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	if doc.TileJSON != "3.0.0" {
		t.Errorf("tilejson = %q", doc.TileJSON)
	}
	want := "http://" + ts.Listener.Addr().String() + "/tiles/{z}/{x}/{y}.png"
	if len(doc.Tiles) != 1 || doc.Tiles[0] != want {
		t.Errorf("tiles = %v, want [%s]", doc.Tiles, want)
	}
	if doc.Attribution != "© OpenStreetMap contributors" {
		t.Errorf("attribution = %q", doc.Attribution)
	}
}

func TestNewRequiresRendererForVectorTiles(t *testing.T) {
	path := writeFixture(t, "pbf", []fixtureTile{{0, 0, 0, gzipped(t, sampleMVT(t))}})
	src, err := source.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err := New(Config{Source: src}); err == nil {
		t.Fatal("expected error when vector source has no renderer")
	}
}
