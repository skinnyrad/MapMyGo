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

func TestRenderDrawsLabels(t *testing.T) {
	st, err := style.Parse([]byte(`{"version":8,"layers":[
		{"id":"bg","type":"background","paint":{"background-color":"#ffffff"}},
		{"id":"names","type":"symbol","source-layer":"place",
		 "layout":{"text-field":"{name}","text-size":20},
		 "paint":{"text-color":"#000000"}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	f := geojson.NewFeature(orb.Point{2048, 2048})
	f.Properties = geojson.Properties{"name": "Oslo"}
	dup := geojson.NewFeature(orb.Point{2060, 2050}) // overlaps the first: dropped
	dup.Properties = geojson.Properties{"name": "Oslo"}
	data, err := mvt.Marshal(mvt.NewLayers(map[string]*geojson.FeatureCollection{
		"place": {Features: []*geojson.Feature{f, dup}},
	}))
	if err != nil {
		t.Fatal(err)
	}

	out, err := New(st, 256).Render(data, 10, Subtile{})
	if err != nil {
		t.Fatal(err)
	}
	_, _, at := decodePNG(t, out)
	dark := 0
	for y := 100; y < 156; y++ {
		for x := 80; x < 176; x++ {
			if r, _, _, _ := at(x, y); r < 0x8000 {
				dark++
			}
		}
	}
	if dark < 30 {
		t.Errorf("expected label pixels around the centre, found %d dark pixels", dark)
	}
	if r, _, _, _ := at(5, 5); r != 0xffff {
		t.Errorf("corner should stay background, got %x", r)
	}
}

func pixel(t *testing.T, out []byte, x, y int) [3]uint32 {
	t.Helper()
	_, _, at := decodePNG(t, out)
	r, g, b, _ := at(x, y)
	return [3]uint32{r >> 8, g >> 8, b >> 8}
}

func marshal(t *testing.T, layers map[string][]*geojson.Feature) []byte {
	t.Helper()
	fc := map[string]*geojson.FeatureCollection{}
	for name, fs := range layers {
		fc[name] = &geojson.FeatureCollection{Features: fs}
	}
	data, err := mvt.Marshal(mvt.NewLayers(fc))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func feature(g orb.Geometry, props map[string]any) *geojson.Feature {
	f := geojson.NewFeature(g)
	f.Properties = geojson.Properties(props)
	return f
}

func TestRenderDataDrivenFillAndCircle(t *testing.T) {
	st, err := style.Parse([]byte(`{"version":8,"layers":[
		{"id":"bg","type":"background","paint":{"background-color":"#ffffff"}},
		{"id":"a","type":"fill","source-layer":"area","paint":{
			"fill-color":["match",["get","class"],"park","#00ff00","#0000ff"]}},
		{"id":"dots","type":"circle","source-layer":"pt","paint":{
			"circle-radius":["case",[">",["get","rank"],5],2,8],"circle-color":"#ff0000"}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	left := orb.Polygon{{{100, 100}, {1900, 100}, {1900, 1500}, {100, 1500}, {100, 100}}}
	right := orb.Polygon{{{2200, 100}, {3900, 100}, {3900, 1500}, {2200, 1500}, {2200, 100}}}
	data := marshal(t, map[string][]*geojson.Feature{
		"area": {feature(left, map[string]any{"class": "park"}), feature(right, map[string]any{"class": "other"})},
		"pt": {
			feature(orb.Point{1024, 3000}, map[string]any{"rank": int64(1)}), // big dot
			feature(orb.Point{3072, 3000}, map[string]any{"rank": int64(9)}), // small dot
		},
	})
	out, err := New(st, 256).Render(data, 10, Subtile{})
	if err != nil {
		t.Fatal(err)
	}
	if got := pixel(t, out, 60, 40); got != [3]uint32{0, 255, 0} {
		t.Errorf("park polygon = %v, want green", got)
	}
	if got := pixel(t, out, 200, 40); got != [3]uint32{0, 0, 255} {
		t.Errorf("other polygon = %v, want blue", got)
	}
	if got := pixel(t, out, 64+6, 188); got != [3]uint32{255, 0, 0} {
		t.Errorf("rank 1 dot should be radius 8, pixel = %v", got)
	}
	if got := pixel(t, out, 192+6, 188); got == [3]uint32{255, 0, 0} {
		t.Errorf("rank 9 dot should be radius 2, but the pixel 6px away is red")
	}
}

func TestRenderDashedLineAndPolygonOutline(t *testing.T) {
	st, err := style.Parse([]byte(`{"version":8,"layers":[
		{"id":"bg","type":"background","paint":{"background-color":"#ffffff"}},
		{"id":"dash","type":"line","source-layer":"l","paint":{
			"line-color":"#000000","line-width":4,"line-dasharray":[2,2]}},
		{"id":"outline","type":"line","source-layer":"a","paint":{"line-color":"#ff0000","line-width":2}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	data := marshal(t, map[string][]*geojson.Feature{
		"l": {feature(orb.LineString{{0, 512}, {4096, 512}}, nil)},
		"a": {feature(orb.Polygon{{{1000, 2000}, {3000, 2000}, {3000, 3500}, {1000, 3500}, {1000, 2000}}}, nil)},
	})
	out, err := New(st, 256).Render(data, 10, Subtile{})
	if err != nil {
		t.Fatal(err)
	}
	// Along y=32 the line alternates 8px on, 8px off.
	on, off := 0, 0
	for x := 0; x < 256; x++ {
		if pixel(t, out, x, 32)[0] < 128 {
			on++
		} else {
			off++
		}
	}
	if on < 80 || off < 80 {
		t.Errorf("dashes: %d px on, %d px off; want about half each", on, off)
	}
	// The polygon is outlined, not filled.
	if got := pixel(t, out, 128, 160); got != [3]uint32{255, 255, 255} {
		t.Errorf("polygon interior = %v, want untouched background", got)
	}
	if got := pixel(t, out, 62, 160); got[1] > 100 {
		t.Errorf("polygon edge = %v, want red", got)
	}
}

func TestRenderPolygonLabelWrapsAndAnchors(t *testing.T) {
	st, err := style.Parse([]byte(`{"version":8,"layers":[
		{"id":"bg","type":"background","paint":{"background-color":"#ffffff"}},
		{"id":"names","type":"symbol","source-layer":"park",
		 "layout":{"text-field":"{name}","text-size":16,"text-max-width":4,"text-anchor":"top"},
		 "paint":{"text-color":"#000000"}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	sq := orb.Polygon{{{1024, 1024}, {3072, 1024}, {3072, 3072}, {1024, 3072}, {1024, 1024}}}
	data := marshal(t, map[string][]*geojson.Feature{
		"park": {feature(sq, map[string]any{"name": "Big Green Park"})},
	})
	out, err := New(st, 256).Render(data, 10, Subtile{})
	if err != nil {
		t.Fatal(err)
	}
	_, _, at := decodePNG(t, out)
	// The label is centred on (128,128), wrapped to several lines, hanging below it.
	var above, below int
	for y := 0; y < 256; y++ {
		for x := 0; x < 256; x++ {
			if r, _, _, _ := at(x, y); r < 0x8000 {
				if y < 126 {
					above++
				} else {
					below++
				}
			}
		}
	}
	if above != 0 || below < 50 {
		t.Errorf("text-anchor top: %d dark pixels above the point, %d below", above, below)
	}
}

func TestLabelsFromNeighboursAreNotCutOff(t *testing.T) {
	st, err := style.Parse([]byte(`{"version":8,"layers":[
		{"id":"bg","type":"background","paint":{"background-color":"#ffffff"}},
		{"id":"names","type":"symbol","source-layer":"place",
		 "layout":{"text-field":"{name}","text-size":20},"paint":{"text-color":"#000000"}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	// A town just inside the tile to the right: its name reaches back across the edge.
	right := marshal(t, map[string][]*geojson.Feature{
		"place": {feature(orb.Point{100, 2048}, map[string]any{"name": "Oslo Oslo"})},
	})
	centre := marshal(t, map[string][]*geojson.Feature{"place": {}})

	darkNearEdge := func(out []byte) int {
		_, _, at := decodePNG(t, out)
		n := 0
		for y := 100; y < 156; y++ {
			for x := 200; x < 256; x++ {
				if r, _, _, _ := at(x, y); r < 0x8000 {
					n++
				}
			}
		}
		return n
	}

	alone, err := New(st, 256).Render(centre, 10, Subtile{})
	if err != nil {
		t.Fatal(err)
	}
	with, err := New(st, 256).Render(centre, 10, Subtile{}, Neighbor{DX: 1, DY: 0, Data: right})
	if err != nil {
		t.Fatal(err)
	}
	if n := darkNearEdge(alone); n != 0 {
		t.Errorf("without neighbours there should be no label, found %d dark pixels", n)
	}
	if n := darkNearEdge(with); n < 30 {
		t.Errorf("the neighbour's label should reach into this tile, found %d dark pixels", n)
	}
}

func TestOverlappingPolygonsInOneLayerBothFill(t *testing.T) {
	st, err := style.Parse([]byte(`{"version":8,"layers":[
		{"id":"bg","type":"background","paint":{"background-color":"#ffffff"}},
		{"id":"w","type":"fill","source-layer":"water","paint":{"fill-color":"#0000ff"}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	// A sea with a hole for land, and a bay that overlaps both the sea and the land.
	sea := orb.Polygon{
		{{0, 0}, {4096, 0}, {4096, 4096}, {0, 4096}, {0, 0}},
		{{500, 500}, {1500, 500}, {1500, 1500}, {500, 1500}, {500, 500}}, // land
	}
	bay := orb.Polygon{{{1000, 1000}, {2500, 1000}, {2500, 2500}, {1000, 2500}, {1000, 1000}}}
	data := marshal(t, map[string][]*geojson.Feature{
		"water": {feature(sea, nil), feature(bay, nil)},
	})
	out, err := New(st, 256).Render(data, 10, Subtile{})
	if err != nil {
		t.Fatal(err)
	}
	blue := [3]uint32{0, 0, 255}
	if got := pixel(t, out, 100, 100); got != blue { // x=1600/4096*256, inside sea and bay
		t.Errorf("overlap of sea and bay = %v, want blue (not cancelled out)", got)
	}
	if got := pixel(t, out, 40, 40); got == blue { // inside the sea's land hole only
		t.Errorf("the land hole should stay unfilled, got %v", got)
	}
	if got := pixel(t, out, 200, 200); got != blue {
		t.Errorf("open sea = %v, want blue", got)
	}
}
