package render

import (
	"testing"

	"mapmygo/internal/style"
)

// A subtile of a parent tile must show the matching region of the parent at a
// larger scale: the park covers MVT 500-3500, so the bottom-right quadrant
// (MVT 2048-4096) is park up to about 3500 and background beyond it.
func TestRenderSubtileShowsMatchingRegion(t *testing.T) {
	st, err := style.Parse([]byte(`{"version":8,"layers":[
		{"id":"bg","type":"background","paint":{"background-color":"#ffffff"}},
		{"id":"park","type":"fill","source-layer":"landuse","filter":["==","class","park"],
		 "paint":{"fill-color":"#00ff00"}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}

	out, err := New(st, 256).Render(testTile(t), 15, Subtile{Levels: 1, X: 1, Y: 1})
	if err != nil {
		t.Fatal(err)
	}
	_, _, at := decodePNG(t, out)

	r, g, b, _ := at(10, 10) // MVT ~2128, inside the park
	if !(g > 200 && r < 100 && b < 100) {
		t.Errorf("inside pixel = (%d,%d,%d), want green", r>>8, g>>8, b>>8)
	}
	r, g, b, _ = at(250, 250) // MVT ~4048, past the park
	if !(r > 200 && g > 200 && b > 200) {
		t.Errorf("outside pixel = (%d,%d,%d), want white", r>>8, g>>8, b>>8)
	}
}
