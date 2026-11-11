package render

import (
	"bytes"
	"image/png"
	"testing"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/mvt"
	"github.com/paulmach/orb/geojson"

	"mapmygo/internal/style"
)

func testTile(t *testing.T) []byte {
	t.Helper()
	square := orb.Polygon{{{500, 500}, {3500, 500}, {3500, 3500}, {500, 3500}, {500, 500}}}
	road := orb.LineString{{0, 2048}, {4096, 2048}}

	poly := geojson.NewFeature(square)
	poly.Properties = geojson.Properties{"class": "park"}
	line := geojson.NewFeature(road)
	line.Properties = geojson.Properties{"class": "motorway"}

	layers := mvt.NewLayers(map[string]*geojson.FeatureCollection{
		"landuse":        {Features: []*geojson.Feature{poly}},
		"transportation": {Features: []*geojson.Feature{line}},
	})
	data, err := mvt.Marshal(layers)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func decodePNG(t *testing.T, data []byte) (w, h int, at func(x, y int) (r, g, b, a uint32)) {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	b := img.Bounds()
	return b.Dx(), b.Dy(), func(x, y int) (uint32, uint32, uint32, uint32) {
		return img.At(x, y).RGBA()
	}
}

func TestRenderDrawsFillAndLine(t *testing.T) {
	st, err := style.Parse([]byte(`{"version":8,"layers":[
		{"id":"bg","type":"background","paint":{"background-color":"#ffffff"}},
		{"id":"park","type":"fill","source-layer":"landuse","filter":["==","class","park"],
		 "paint":{"fill-color":"#00ff00"}},
		{"id":"road","type":"line","source-layer":"transportation",
		 "paint":{"line-color":"#ff0000","line-width":4}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}

	out, err := New(st, 256).Render(testTile(t), 10, Subtile{})
	if err != nil {
		t.Fatal(err)
	}
	w, h, at := decodePNG(t, out)
	if w != 256 || h != 256 {
		t.Fatalf("size = %dx%d, want 256x256", w, h)
	}

	// Center of the green square (tile coords 2000,2000 scaled to 256px).
	r, g, b, _ := at(32, 32)
	if !(g > 200 && r < 100 && b < 100) {
		t.Errorf("park pixel = (%d,%d,%d), want green", r>>8, g>>8, b>>8)
	}
	// On the road (tile y=2048 scaled to 128px).
	r, g, b, _ = at(128, 128)
	if !(r > 200 && g < 100 && b < 100) {
		t.Errorf("road pixel = (%d,%d,%d), want red", r>>8, g>>8, b>>8)
	}
	// Corner is outside the park and off the road: background white.
	r, g, b, _ = at(2, 2)
	if !(r > 200 && g > 200 && b > 200) {
		t.Errorf("background pixel = (%d,%d,%d), want white", r>>8, g>>8, b>>8)
	}
}

func TestRenderSkipsLayersWithoutSourceData(t *testing.T) {
	st, err := style.Parse([]byte(`{"version":8,"layers":[
		{"id":"water","type":"fill","source-layer":"water","paint":{"fill-color":"#0000ff"}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	out, err := New(st, 256).Render(testTile(t), 10, Subtile{})
	if err != nil {
		t.Fatal(err)
	}
	_, _, at := decodePNG(t, out)
	if _, _, _, a := at(128, 128); a != 0 {
		t.Errorf("expected transparent output, alpha = %d", a)
	}
}
