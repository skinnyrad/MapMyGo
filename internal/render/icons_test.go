package render

import (
	"math"
	"testing"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/mvt"
	"github.com/paulmach/orb/geojson"

	"mapmygo/internal/style"
)

const iconStyleHead = `{"version":8,"layers":[{"id":"bg","type":"background","paint":{"background-color":"#ffffff"}},`

func poiTile(t *testing.T, pts ...*geojson.Feature) []byte {
	t.Helper()
	data, err := mvt.Marshal(mvt.NewLayers(map[string]*geojson.FeatureCollection{
		"poi": {Features: pts},
	}))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func poi(x, y float64, class string) *geojson.Feature {
	return feature(orb.Point{x, y}, map[string]any{"class": class, "name": "WWWW"})
}

func renderPOI(t *testing.T, layer string, size int, data []byte) []byte {
	t.Helper()
	st, err := style.Parse([]byte(iconStyleHead + layer + `]}`))
	if err != nil {
		t.Fatal(err)
	}
	out, err := New(st, size).Render(data, 16, Subtile{})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func near(got [3]uint32, r, g, b uint32) bool {
	d := func(a, b uint32) float64 { return math.Abs(float64(a) - float64(b)) }
	return d(got[0], r) < 16 && d(got[1], g) < 16 && d(got[2], b) < 16
}

// The badge is a disc in the category colour; a point a little left of the
// centre is inside the disc but outside the white glyph.
func TestRenderDrawsSpriteIcons(t *testing.T) {
	const layer = `{"id":"i","type":"symbol","source-layer":"poi","layout":{"icon-image":["coalesce",["image",["get","class"]],["image","marker"]]}}`
	out := renderPOI(t, layer, 256, poiTile(t, poi(2048, 2048, "cafe"), poi(3500, 2048, "no_such_class")))

	if got := pixel(t, out, 128-7, 128); !near(got, 0xe0, 0x8a, 0x3c) {
		t.Errorf("cafe icon colour = %v, want orange", got)
	}
	if got := pixel(t, out, 3500/16-7, 128); !near(got, 0x8a, 0x8f, 0x98) {
		t.Errorf("unknown class should use the marker icon, got %v", got)
	}
	if got := pixel(t, out, 5, 5); got != [3]uint32{255, 255, 255} {
		t.Errorf("background changed: %v", got)
	}
}

func TestRenderIconWithoutFallbackDrawsNothing(t *testing.T) {
	const layer = `{"id":"i","type":"symbol","source-layer":"poi","layout":{"icon-image":["image",["get","class"]]}}`
	out := renderPOI(t, layer, 256, poiTile(t, poi(2048, 2048, "no_such_class")))
	if got := pixel(t, out, 128-7, 128); got != [3]uint32{255, 255, 255} {
		t.Errorf("an icon that does not exist was drawn: %v", got)
	}
}

func TestRenderIconSizeFollowsTileSize(t *testing.T) {
	const layer = `{"id":"i","type":"symbol","source-layer":"poi","layout":{"icon-image":"cafe","icon-size":1}}`
	for _, size := range []int{256, 512} {
		out := renderPOI(t, layer, size, poiTile(t, poi(2048, 2048, "cafe")))
		c := size / 2
		// Badge radius is 10 style pixels, scaled with the tile.
		inside := c - int(8*float64(size)/256)
		outside := c - int(14*float64(size)/256)
		if got := pixel(t, out, inside, c); !near(got, 0xe0, 0x8a, 0x3c) {
			t.Errorf("size %d: inside the badge = %v", size, got)
		}
		if got := pixel(t, out, outside, c); got != [3]uint32{255, 255, 255} {
			t.Errorf("size %d: outside the badge = %v, want background", size, got)
		}
	}
}

func TestRenderOverlappingIconsAreDropped(t *testing.T) {
	const layer = `{"id":"i","type":"symbol","source-layer":"poi","layout":{"icon-image":"cafe"}}`
	// 5 px apart (x=128 and 133): the second icon collides with the first. The
	// third is clear.
	out := renderPOI(t, layer, 256, poiTile(t, poi(2048, 2048, "cafe"), poi(2128, 2048, "cafe"), poi(3000, 2048, "cafe")))
	// The first badge ends at x=138. A second one centred on x=133 would reach 143.
	if got := pixel(t, out, 133+7, 128); got != [3]uint32{255, 255, 255} {
		t.Errorf("the colliding icon was drawn: %v", got)
	}
	if got := pixel(t, out, 3000/16-7, 128); !near(got, 0xe0, 0x8a, 0x3c) {
		t.Errorf("the separate icon is missing: %v", got)
	}
}

// With text-optional the icon survives when its text collides; without it the
// whole symbol is dropped.
func TestRenderTextOptionalKeepsIcon(t *testing.T) {
	tile := poiTile(t, poi(2048, 2048, "cafe"), poi(3008, 2048, "cafe"))
	layer := func(optional string) string {
		return `{"id":"i","type":"symbol","source-layer":"poi","layout":{"icon-image":"cafe","text-field":"{name}","text-size":20,"text-anchor":"top","text-offset":[0,1.5]` + optional + `},"paint":{"text-color":"#000000"}}`
	}
	// The second feature's text overlaps the first's.
	if got := pixel(t, renderPOI(t, layer(`,"text-optional":true`), 256, tile), 188-7, 128); !near(got, 0xe0, 0x8a, 0x3c) {
		t.Errorf("text-optional: second icon = %v, want drawn", got)
	}
	if got := pixel(t, renderPOI(t, layer(``), 256, tile), 188-7, 128); got != [3]uint32{255, 255, 255} {
		t.Errorf("not optional: second symbol should be dropped whole, got %v", got)
	}
	// The first feature has room for both in either case.
	if got := pixel(t, renderPOI(t, layer(``), 256, tile), 128-7, 128); !near(got, 0xe0, 0x8a, 0x3c) {
		t.Errorf("first icon = %v, want drawn", got)
	}
}

func TestDefaultStyleRendersPOIIcon(t *testing.T) {
	st, err := style.Default()
	if err != nil {
		t.Fatal(err)
	}
	f := feature(orb.Point{2048, 2048}, map[string]any{"class": "hospital", "name": "General"})
	out, err := New(st, 256).Render(poiTile(t, f), 17, Subtile{})
	if err != nil {
		t.Fatal(err)
	}
	// At zoom 17 the icon is about 13 px wide. The dot beneath it has a radius of
	// under 5 px with its outline, so red 5 or 6 px from the centre is the badge.
	found := false
	for dx := -6; dx <= -5 && !found; dx++ {
		p := pixel(t, out, 128+dx, 128)
		found = int(p[0])-int(p[1]) > 80 && int(p[0])-int(p[2]) > 80
	}
	if !found {
		t.Error("default style did not draw the hospital icon")
	}
}
