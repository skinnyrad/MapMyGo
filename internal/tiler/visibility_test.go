package tiler

import (
	"testing"

	"github.com/paulmach/orb"

	"mapmygo/internal/classify"
)

func areaSource(kind uint8, geom orb.Geometry, areaZoom uint8) attrSource {
	return attrSource{kinds: []uint8{kind}, attrs: []uint8{0}, names: []string{""}, geoms: []orb.Geometry{geom}, areas: []uint8{areaZoom}}
}

func TestVisibilityMinZoom(t *testing.T) {
	kind := kindOf(t, "building", "building")
	n := len(classify.Kinds)
	kindMin, floor, area := make([]int, n), make([]int, n), make([]classify.AreaRule, n)
	kindMin[kind], floor[kind] = 13, 13

	src := func(az uint8) Source { return areaSource(kind, orb.Point{0.5, 0.5}, az) }
	for _, tc := range []struct {
		name string
		rule classify.AreaRule
		kz   int
		az   uint8
		want int
	}{
		{"no rule ignores the area zoom", classify.NoArea, 13, 14, 13},
		{"by area: a small building waits for 14", classify.ByArea, 13, 14, 14},
		{"by area: a big one still waits for the kind's 13", classify.ByArea, 13, 11, 13},
		{"by area: a kind moved later wins", classify.ByArea, 15, 12, 15},
		{"by area: no area zoom (0) leaves the kind's", classify.ByArea, 13, 0, 13},
		// Residential: small land (area zoom 0) keeps the kind's zoom, big land
		// comes by area and the kind's zoom is not applied.
		{"residential small keeps the kind's zoom", classify.ResidentialArea, 8, 0, 8},
		{"residential big comes by area, before the kind's zoom", classify.ResidentialArea, 8, 5, 5},
		{"residential big comes by area, even after the kind's zoom", classify.ResidentialArea, 8, 9, 9},
	} {
		kindMin[kind], area[kind], floor[kind] = tc.kz, tc.rule, 0
		v := visibility{kindMin: kindMin, floor: floor, area: area}
		if got := v.minZoom(src(tc.az), 0); got != tc.want {
			t.Errorf("%s: zoom %d, want %d", tc.name, got, tc.want)
		}
	}
	// A big piece of residential land never comes before its layer starts.
	kindMin[kind], area[kind], floor[kind] = 8, classify.ResidentialArea, 6
	if got := (visibility{kindMin: kindMin, floor: floor, area: area}).minZoom(src(2), 0); got != 6 {
		t.Errorf("residential with area zoom 2 and layer floor 6 = %d, want 6", got)
	}
	// With no rules at all (nil), it is the kind's zoom.
	kindMin[kind] = 13
	if got := (visibility{kindMin: kindMin}).minZoom(src(14), 0); got != 13 {
		t.Errorf("nil rules: zoom %d, want 13", got)
	}
}

// A polygon is in the tiles from its area zoom, and only when the rule is on.
func TestAreaZoomControlsWhichZoomsHaveThePolygon(t *testing.T) {
	bldg := kindOf(t, "building", "building")
	square := orb.Polygon{{{0.3, 0.4}, {0.3001, 0.4}, {0.3001, 0.4001}, {0.3, 0.4001}, {0.3, 0.4}}} // large enough to survive at every zoom here
	enabled, minZ := allKinds()
	zooms := func(areaZoom uint8, ruleOn bool) map[int]bool {
		opts := Options{MinZoom: 8, MaxZoom: 14, Workers: 2, KindEnabled: enabled, KindMinZoom: minZ}
		if ruleOn {
			opts.KindArea = make([]classify.AreaRule, len(classify.Kinds))
			opts.KindArea[bldg] = classify.ByArea
		}
		seen := map[int]bool{}
		_, err := Generate(areaSource(bldg, square, areaZoom), opts, func(tl Tile) error {
			seen[tl.Z] = true
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return seen
	}

	on := zooms(12, true)
	for z := 8; z <= 14; z++ {
		if want := z >= 12; on[z] != want {
			t.Errorf("rule on, area zoom 12: present at z%d = %v, want %v", z, on[z], want)
		}
	}
	off := zooms(12, false)
	for z := 8; z <= 14; z++ {
		if !off[z] {
			t.Errorf("rule off: missing at z%d; the area zoom must not matter", z)
		}
	}
	if on14 := zooms(14, true); on14[13] || !on14[14] {
		t.Errorf("area zoom 14: present at 13 = %v, at 14 = %v", on14[13], on14[14])
	}
}

// Residential land through Generate: small keeps the kind's zoom, big comes early.
func TestResidentialLandThroughGenerate(t *testing.T) {
	res := kindOf(t, "landuse", "residential")
	square := orb.Polygon{{{0.3, 0.4}, {0.3002, 0.4}, {0.3002, 0.4002}, {0.3, 0.4002}, {0.3, 0.4}}}
	enabled, minZ := allKinds()
	minZ[res] = 10 // the kind's own zoom, for small land
	run := func(areaZoom uint8) map[int]bool {
		opts := Options{MinZoom: 6, MaxZoom: 14, Workers: 2, KindEnabled: enabled, KindMinZoom: minZ,
			KindArea: make([]classify.AreaRule, len(classify.Kinds))}
		opts.KindArea[res] = classify.ResidentialArea
		seen := map[int]bool{}
		if _, err := Generate(areaSource(res, square, areaZoom), opts, func(tl Tile) error { seen[tl.Z] = true; return nil }); err != nil {
			t.Fatal(err)
		}
		return seen
	}
	small, big := run(0), run(7)
	if small[9] || !small[10] {
		t.Errorf("small residential land: z9 = %v, z10 = %v, want absent then present (kind zoom 10)", small[9], small[10])
	}
	if big[6] || !big[7] || !big[8] {
		t.Errorf("big residential land (area zoom 7): z6 = %v, z7 = %v: it should come at 7, before the kind's 10", big[6], big[7])
	}
}
