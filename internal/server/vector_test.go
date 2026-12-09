package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"mapmygo/internal/style"
)

// getRaw fetches url without Go's transparent gzip handling, so the test sees
// exactly what a browser would receive.
func getRaw(t *testing.T, url string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, body
}

func TestVectorTilePassthrough(t *testing.T) {
	mvt := sampleMVT(t)
	gz := gzipped(t, mvt)
	path := writeFixture(t, "pbf", []fixtureTile{{0, 0, 0, gz}, {1, 0, 0, mvt}})
	ts, _ := newTestServer(t, path)

	resp, body := getRaw(t, ts.URL+"/vector/0/0/0.pbf")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if resp.Header.Get("Content-Encoding") != "gzip" || !bytes.Equal(body, gz) {
		t.Errorf("gzip tile not passed through: encoding=%q, %d bytes", resp.Header.Get("Content-Encoding"), len(body))
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/x-protobuf" {
		t.Errorf("content-type = %q", ct)
	}

	resp, body = getRaw(t, ts.URL+"/vector/1/0/0")
	if resp.Header.Get("Content-Encoding") != "" || !bytes.Equal(body, mvt) {
		t.Errorf("plain tile altered: encoding=%q, %d bytes", resp.Header.Get("Content-Encoding"), len(body))
	}

	if resp, _ = getRaw(t, ts.URL+"/vector/2/1/1.pbf"); resp.StatusCode != http.StatusNoContent {
		t.Errorf("missing tile status = %d, want 204", resp.StatusCode)
	}
	if resp, _ = getRaw(t, ts.URL+"/vector/99/0/0.pbf"); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("bad zoom status = %d, want 400", resp.StatusCode)
	}
}

func TestVectorRoutesAbsentForRasterSources(t *testing.T) {
	path := writeFixture(t, "png", []fixtureTile{{0, 0, 0, []byte("png")}})
	ts, _ := newTestServer(t, path)
	for _, p := range []string{"/vector/0/0/0.pbf", "/vector.json", "/style.json", "/fonts/Open%20Sans%20Regular/0-255.pbf", "/vector"} {
		if resp := get(t, ts.URL+p); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", p, resp.StatusCode)
		}
	}
	// The Leaflet viewer is the only viewer, at / and /raster.
	for _, p := range []string{"/", "/raster"} {
		resp, body := getRaw(t, ts.URL+p)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "leaflet.js") {
			t.Errorf("%s: status = %d, leaflet page = %v", p, resp.StatusCode, strings.Contains(string(body), "leaflet.js"))
		}
	}
}

func TestVectorJSONAndStyle(t *testing.T) {
	path := writeFixture(t, "pbf", []fixtureTile{{0, 0, 0, gzipped(t, sampleMVT(t))}})
	ts, _ := newTestServer(t, path)
	host := ts.Listener.Addr().String()

	var tj struct {
		Tiles        []string         `json:"tiles"`
		MaxZoom      int              `json:"maxzoom"`
		VectorLayers []map[string]any `json:"vector_layers"`
	}
	if err := json.NewDecoder(get(t, ts.URL+"/vector.json").Body).Decode(&tj); err != nil {
		t.Fatal(err)
	}
	if want := "http://" + host + "/vector/{z}/{x}/{y}.pbf"; len(tj.Tiles) != 1 || tj.Tiles[0] != want {
		t.Errorf("tiles = %v, want [%s]", tj.Tiles, want)
	}

	var st struct {
		Glyphs  string                       `json:"glyphs"`
		Sources map[string]map[string]string `json:"sources"`
		Layers  []map[string]any             `json:"layers"`
	}
	if err := json.NewDecoder(get(t, ts.URL+"/style.json").Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	if want := "http://" + host + "/fonts/{fontstack}/{range}.pbf"; st.Glyphs != want {
		t.Errorf("glyphs = %q, want %q", st.Glyphs, want)
	}
	if got := st.Sources[vectorSourceID]["url"]; got != "http://"+host+"/vector.json" {
		t.Errorf("source url = %q", got)
	}
	if len(st.Layers) == 0 {
		t.Fatal("style has no layers")
	}
	for _, l := range st.Layers {
		want := vectorSourceID
		if l["type"] == "background" {
			want = ""
		}
		if got, _ := l["source"].(string); got != want {
			t.Errorf("layer %v source = %q, want %q", l["id"], got, want)
		}
	}
}

func TestGlyphs(t *testing.T) {
	path := writeFixture(t, "pbf", []fixtureTile{{0, 0, 0, gzipped(t, sampleMVT(t))}})
	ts, _ := newTestServer(t, path)

	for _, p := range []string{
		"/fonts/Open%20Sans%20Regular/0-255.pbf",               // alias used by the default style
		"/fonts/KlokanTech%20Noto%20Sans%20Bold/256-511.pbf",   // bundled name
		"/fonts/Unknown%20Font,Open%20Sans%20Italic/0-255.pbf", // falls back along the stack
	} {
		resp, body := getRaw(t, ts.URL+p)
		if resp.StatusCode != http.StatusOK || len(body) == 0 {
			t.Errorf("%s: status = %d, %d bytes", p, resp.StatusCode, len(body))
		}
	}
	// A range we do not ship is an empty glyph file, not a 404.
	resp, body := getRaw(t, ts.URL+"/fonts/Open%20Sans%20Regular/9984-10239.pbf")
	if resp.StatusCode != http.StatusOK || len(body) != 0 {
		t.Errorf("unbundled range: status = %d, %d bytes; want 200 and empty", resp.StatusCode, len(body))
	}
	for _, p := range []string{
		"/fonts/Nope/0-255.pbf", // font not bundled at all
		"/fonts/..%2F..%2Fserver/0-255.pbf",
		"/fonts/Open%20Sans%20Regular/..%2Fx.pbf",
	} {
		if resp := get(t, ts.URL+p); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", p, resp.StatusCode)
		}
	}
}

func TestViewerPages(t *testing.T) {
	path := writeFixture(t, "pbf", []fixtureTile{{0, 0, 0, gzipped(t, sampleMVT(t))}})
	ts, _ := newTestServer(t, path)

	for p, want := range map[string]string{
		"/":                                "maplibre-gl.js",
		"/vector":                          "maplibre-gl.js",
		"/raster":                          "leaflet.js",
		"/static/maplibre/maplibre-gl.js":  "maplibre",
		"/static/maplibre/maplibre-gl.css": "maplibregl",
		"/static/favicon.svg":              "prefers-color-scheme",
	} {
		resp, body := getRaw(t, ts.URL+p)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), want) {
			t.Errorf("%s: status = %d, contains %q = %v", p, resp.StatusCode, want, strings.Contains(string(body), want))
		}
	}
}

func TestShiftStyleZoom(t *testing.T) {
	var layers []any
	if err := json.Unmarshal([]byte(`[
	  {"id":"a","type":"circle","minzoom":15,"maxzoom":20,
	   "paint":{"circle-radius":["interpolate",["linear"],["zoom"],14,2,18,6],
	            "circle-color":"#f00"}},
	  {"id":"b","type":"line","minzoom":0,
	   "paint":{"line-width":{"stops":[[10,1],[16,4]]},
	            "line-opacity":["step",["zoom"],0,12,0.5,16,1],
	            "line-color":["case",["==",["get","class"],"x"],"#000","#fff"]}}
	]`), &layers); err != nil {
		t.Fatal(err)
	}
	shiftStyleZoom(layers, 1)
	out, _ := json.Marshal(layers)
	got := string(out)
	for _, want := range []string{
		`"minzoom":14`, `"maxzoom":19`, // layer zoom range
		`["interpolate",["linear"],["zoom"],13,2,17,6]`,     // interpolate stops, values untouched
		`{"stops":[[9,1],[15,4]]}`,                          // legacy zoom function
		`["step",["zoom"],0,11,0.5,15,1]`,                   // step thresholds
		`"minzoom":0`,                                       // clamped at zero
		`["case",["==",["get","class"],"x"],"#000","#fff"]`, // other expressions untouched
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %s", want, got)
		}
	}
}

func TestStyleZoomShiftFollowsTileSize(t *testing.T) {
	path := writeFixture(t, "pbf", []fixtureTile{{0, 0, 0, gzipped(t, sampleMVT(t))}})
	ts, _ := newTestServer(t, path) // 256px tiles: MapLibre zoom is one lower
	var st struct {
		Layers []map[string]any `json:"layers"`
	}
	if err := json.NewDecoder(get(t, ts.URL+"/style.json").Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	var orig struct {
		Layers []map[string]any `json:"layers"`
	}
	if err := json.Unmarshal(style.DefaultJSON(), &orig); err != nil {
		t.Fatal(err)
	}
	for i, l := range orig.Layers {
		oz, ok := l["minzoom"].(float64)
		if !ok || oz < 1 {
			continue
		}
		if got := st.Layers[i]["minzoom"]; got != oz-1 {
			t.Errorf("layer %v minzoom = %v, want %v", l["id"], got, oz-1)
		}
	}
}
