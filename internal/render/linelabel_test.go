package render

import (
	"math"
	"testing"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/geojson"

	"mapmygo/internal/style"
)

// A long road is labelled repeatedly along its length, so zooming in on any part
// of it (here, each eighth of a tile at 8x overzoom) is likely to show its name.
func TestLineLabelsRepeatAlongRoad(t *testing.T) {
	st, err := style.Parse([]byte(`{"version":8,"layers":[
		{"id":"bg","type":"background","paint":{"background-color":"#ffffff"}},
		{"id":"names","type":"symbol","source-layer":"transportation_name",
		 "layout":{"text-field":"{name}","text-size":14,"symbol-placement":"line"},
		 "paint":{"text-color":"#000000"}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	road := feature(orb.LineString{{0, 2000}, {4096, 2000}}, map[string]any{"name": "Main Street"})
	data := marshal(t, map[string][]*geojson.Feature{"transportation_name": {road}})

	labelled := 0
	for x := 0; x < 8; x++ {
		out, err := New(st, 256).Render(data, 17, Subtile{Levels: 3, X: x, Y: 3})
		if err != nil {
			t.Fatal(err)
		}
		_, _, at := decodePNG(t, out)
		dark := 0
		for py := 0; py < 256; py++ {
			for px := 0; px < 256; px++ {
				if r, _, _, _ := at(px, py); r < 0x8000 {
					dark++
				}
			}
		}
		if dark > 20 {
			labelled++
		}
	}
	if labelled < 4 {
		t.Errorf("road name appears in %d of 8 views along the road, want at least 4", labelled)
	}
}

// Rotated text is covered by squares along its baseline, not by one box around
// the whole slanted label, so labels beside its empty corners are not pushed out.
func TestLineBoxesFollowTheText(t *testing.T) {
	const w, h = 120.0, 12.0
	boxes := lineBoxes(100, 100, math.Pi/4, w, h)
	if len(boxes) != 10 {
		t.Fatalf("got %d boxes, want 10", len(boxes))
	}
	// A point in the empty corner of the slanted label's bounding box.
	cornerX, cornerY := 100+w/2*math.Cos(math.Pi/4), 100-w/2*math.Sin(math.Pi/4)
	for _, b := range boxes {
		if cornerX > b.x0 && cornerX < b.x1 && cornerY > b.y0 && cornerY < b.y1 {
			t.Errorf("corner (%.0f,%.0f) of the bounding box is inside box %v", cornerX, cornerY, b)
		}
	}
	// The text's own centre and ends are covered.
	for _, tt := range []float64{-w/2 + 1, 0, w/2 - 1} {
		x, y := 100+tt*math.Cos(math.Pi/4), 100+tt*math.Sin(math.Pi/4)
		covered := false
		for _, b := range boxes {
			covered = covered || (x > b.x0 && x < b.x1 && y > b.y0 && y < b.y1)
		}
		if !covered {
			t.Errorf("point on the text at %.0f is not covered", tt)
		}
	}
}

// When the ideal spot for a road's name is taken, a nearby spot is used.
func TestLineLabelMovesAlongRoadWhenBlocked(t *testing.T) {
	st, err := style.Parse([]byte(`{"version":8,"layers":[
		{"id":"bg","type":"background","paint":{"background-color":"#ffffff"}},
		{"id":"names","type":"symbol","source-layer":"transportation_name",
		 "layout":{"text-field":"{name}","text-size":14,"symbol-placement":"line"},
		 "paint":{"text-color":"#000000"}},
		{"id":"blocker","type":"symbol","source-layer":"place",
		 "layout":{"text-field":"{name}","text-size":14},
		 "paint":{"text-color":"#ff0000"}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	// A 4096-unit road across the tile (256 px, so one label slot, centred at
	// x=128), with a place name sitting on that spot.
	road := feature(orb.LineString{{0, 2048}, {4096, 2048}}, map[string]any{"name": "Main St"})
	place := feature(orb.Point{2048, 2048}, map[string]any{"name": "Blocker"})
	data := marshal(t, map[string][]*geojson.Feature{"transportation_name": {road}, "place": {place}})
	out, err := New(st, 256).Render(data, 10, Subtile{})
	if err != nil {
		t.Fatal(err)
	}
	_, _, at := decodePNG(t, out)
	black := 0
	for y := 0; y < 256; y++ {
		for x := 0; x < 256; x++ {
			if r, g, b, _ := at(x, y); r < 0x4000 && g < 0x4000 && b < 0x4000 {
				black++
			}
		}
	}
	if black < 20 {
		t.Errorf("the road name was dropped instead of moving off the blocked spot (%d dark pixels)", black)
	}
}
