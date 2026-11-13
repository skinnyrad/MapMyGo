package classify

import (
	"math"
	"testing"
)

// worldArea is the area, in world units, of a square whose sides are m metres.
func worldArea(m float64) float64 { return (m / worldMetres) * (m / worldMetres) }

func TestAreaZoomThresholds(t *testing.T) {
	// A square just wider than the pixel size of zoom z-1 first shows at zoom z;
	// just narrower, it waits for the next.
	for z := 1; z <= 13; z++ {
		side := zres[z-1]
		if got := AreaZoom(ByArea, worldArea(side*1.001)); got != uint8(z) {
			t.Errorf("a square %.1f m wide: zoom %d, want %d", side*1.001, got, z)
		}
		want := uint8(z + 1)
		if got := AreaZoom(ByArea, worldArea(side*0.999)); got != want {
			t.Errorf("a square %.1f m wide: zoom %d, want %d", side*0.999, got, want)
		}
	}
}

func TestAreaZoomRealisticFeatures(t *testing.T) {
	// A polygon first shows at the zoom where it is wider than a pixel one zoom
	// lower, i.e. about two pixels wide: zoom 13 needs more than 38.2 m (1,460 m²).
	for _, tc := range []struct {
		name string
		side float64 // metres
		want uint8
	}{
		{"a shed, 5 m", 5, 14},
		{"a house, 12 m", 12, 14},
		{"a large house, 35 m", 35, 14},
		{"a warehouse, 45 m", 45, 13},
		{"a big warehouse, 150 m", 150, 12},
		{"a stadium, 400 m", 400, 10},
		{"a lake, 3 km", 3000, 7},
		{"a large lake, 60 km", 60000, 3},
		{"the Great Lakes, 500 km", 500000, 1},
	} {
		if got := AreaZoom(ByArea, worldArea(tc.side)); got != tc.want {
			t.Errorf("%s: zoom %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestAreaZoomNoRule(t *testing.T) {
	if got := AreaZoom(NoArea, worldArea(1e6)); got != 0 {
		t.Errorf("a kind without the rule got zoom %d", got)
	}
}

// Tilemaker's special case: residential land smaller than a zoom 8 pixel
// squared keeps zoom 8 (here: 0, "use the kind's own zoom"); a bigger one comes by area.
func TestAreaZoomResidential(t *testing.T) {
	small := worldArea(300) // under zres[8] = 611.5 m
	if got := AreaZoom(ResidentialArea, small); got != 0 {
		t.Errorf("small residential land = %d, want 0 (the kind's own zoom)", got)
	}
	if got := AreaZoom(ByArea, small); got != 11 {
		t.Errorf("the same area under the plain rule = %d, want 11", got)
	}
	big := worldArea(20000)
	if got := AreaZoom(ResidentialArea, big); got != AreaZoom(ByArea, big) || got == 0 {
		t.Errorf("big residential land = %d, plain rule %d", got, AreaZoom(ByArea, big))
	}
}

func TestAreaZoomIsNonIncreasingInArea(t *testing.T) {
	prev := uint8(255)
	for side := 1.0; side < 1e7; side *= 1.07 {
		z := AreaZoom(ByArea, worldArea(side))
		if z > prev {
			t.Fatalf("zoom rose from %d to %d as the side grew to %.0f m", prev, z, side)
		}
		prev = z
	}
	if prev != 1 && prev != 2 {
		t.Errorf("a 10,000 km square got zoom %d", prev)
	}
}

func TestRingArea(t *testing.T) {
	sq := func(x0, y0, s float64) ([]float64, []float64) {
		return []float64{x0, x0 + s, x0 + s, x0}, []float64{y0, y0, y0 + s, y0 + s}
	}
	xs, ys := sq(0.2, 0.3, 0.1)
	if got := RingArea(xs, ys); math.Abs(got-0.01) > 1e-12 {
		t.Errorf("area = %v, want 0.01", got)
	}
	// Winding does not matter, and a closed ring (last = first) is the same.
	rx, ry := append([]float64{}, xs...), append([]float64{}, ys...)
	for i, j := 0, len(rx)-1; i < j; i, j = i+1, j-1 {
		rx[i], rx[j], ry[i], ry[j] = rx[j], rx[i], ry[j], ry[i]
	}
	if got := RingArea(rx, ry); math.Abs(got-0.01) > 1e-12 {
		t.Errorf("reversed area = %v", got)
	}
	if got := RingArea(append(xs, xs[0]), append(ys, ys[0])); math.Abs(got-0.01) > 1e-12 {
		t.Errorf("closed area = %v", got)
	}
	if RingArea([]float64{0, 1}, []float64{0, 1}) != 0 {
		t.Error("two points have no area")
	}
}
