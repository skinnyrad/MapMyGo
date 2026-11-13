package tiler

import (
	"testing"

	"github.com/paulmach/orb"

	"mapmygo/internal/classify"
)

func extrasBlob(t *testing.T, tags map[string]string, g classify.Geometry) []byte {
	t.Helper()
	b, _ := classify.AppendExtras(nil, tags, g) // nil when the tags carry nothing
	return b
}

// props encodes one feature at zoom z and returns the properties it was written with.
func propsAt(t *testing.T, src attrSource, z int) map[string]any {
	t.Helper()
	tx, ty := 1<<(z-1), 1<<(z-1)
	raw := newEncoder().encode(src, z, tx, ty, []uint32{0})
	for _, feats := range canon(t, raw) {
		return feats[0].([2]any)[1].(map[string]any)
	}
	t.Fatalf("z%d: nothing written", z)
	return nil
}

func lineAt(z int) orb.Geometry {
	tx, ty := 1<<(z-1), 1<<(z-1)
	return orb.LineString{inTile(z, tx, ty, 100, 100), inTile(z, tx, ty, 3000, 3200)}
}

func polyAt(z int) orb.Geometry {
	tx, ty := 1<<(z-1), 1<<(z-1)
	return orb.Polygon{{inTile(z, tx, ty, 100, 100), inTile(z, tx, ty, 3000, 100), inTile(z, tx, ty, 3000, 3000), inTile(z, tx, ty, 100, 3000), inTile(z, tx, ty, 100, 100)}}
}

func TestRoadAttributesAppearFromTheirZoom(t *testing.T) {
	kind := kindOf(t, "transportation", "residential")
	blob := extrasBlob(t, map[string]string{
		"highway": "residential", "name": "Elm St", "ref": "R1", "bridge": "yes", "layer": "2", "oneway": "yes",
		"surface": "asphalt", "access": "private", "bicycle": "yes", "toll": "yes", "expressway": "yes", "mtb:scale": "1",
	}, classify.Line)
	have := func(z int) map[string]any {
		return propsAt(t, attrSource{kinds: []uint8{kind}, attrs: []uint8{0}, names: []string{""}, geoms: []orb.Geometry{lineAt(z)}, extras: [][]byte{blob}}, z)
	}
	z14 := have(14)
	want := map[string]any{
		"class": "minor", "subclass": "residential", "brunnel": "bridge", "layer": float64(2), "oneway": float64(1),
		"surface": "paved", "access": "private", "bicycle": "yes", "toll": true, "expressway": true, "mtb_scale": "1",
	}
	for k, v := range want {
		if z14[k] != v {
			t.Errorf("z14 %s = %v (%T), want %v", k, z14[k], z14[k], v)
		}
	}
	if _, ok := z14["name"]; ok {
		t.Error("a road's name belongs to transportation_name, not transportation")
	}
	if _, ok := z14["ref"]; ok {
		t.Error("a road's ref belongs to transportation_name, not transportation")
	}
	// Each attribute starts at its zoom: expressway 7, layer/access/bicycle/toll 9, mtb 10, surface 12.
	for z, absent := range map[int][]string{
		6:  {"expressway", "layer", "access", "toll", "surface", "mtb_scale"},
		8:  {"layer", "access", "toll", "surface", "mtb_scale"},
		9:  {"mtb_scale", "surface"},
		11: {"surface"},
	} {
		got := have(z)
		for _, k := range absent {
			if _, ok := got[k]; ok {
				t.Errorf("z%d writes %s too early", z, k)
			}
		}
	}
	z8 := have(8)
	if z8["expressway"] != true || z8["brunnel"] != "bridge" || z8["oneway"] != float64(1) {
		t.Errorf("z8 lost an attribute that starts earlier: %v", z8)
	}
	if got := have(9); got["layer"] != float64(2) || got["toll"] != true || got["access"] != "private" {
		t.Errorf("z9 = %v", got)
	}
	if got := have(12); got["surface"] != "paved" {
		t.Errorf("z12 = %v", got)
	}
}

func TestRoadDefaultsAndKinds(t *testing.T) {
	get := func(class string, tags map[string]string, z int) map[string]any {
		kind := kindOf(t, "transportation", class)
		var blob []byte
		if tags != nil {
			blob = extrasBlob(t, tags, classify.Line)
		}
		return propsAt(t, attrSource{kinds: []uint8{kind}, attrs: []uint8{0}, names: []string{""}, geoms: []orb.Geometry{lineAt(z)}, extras: [][]byte{blob}}, z)
	}
	p := get("primary", nil, 12)
	if p["layer"] != float64(0) || p["toll"] != false {
		t.Errorf("a plain road has layer 0 and toll false: %v", p)
	}
	if _, ok := p["oneway"]; ok {
		t.Error("oneway is only written when set")
	}
	if l := get("primary_link", nil, 12); l["ramp"] != float64(1) || l["class"] != "primary" {
		t.Errorf("a link is a ramp of its class: %v", l)
	}
	r := get("rail", map[string]string{"railway": "rail", "service": "yard", "oneway": "yes"}, 14)
	if _, ok := r["toll"]; ok {
		t.Errorf("rail has no toll: %v", r)
	}
	if _, ok := r["oneway"]; ok {
		t.Errorf("rail has no oneway: %v", r)
	}
	if r["service"] != "yard" || r["subclass"] != "rail" {
		t.Errorf("rail = %v", r)
	}
	if s := get("service", map[string]string{"highway": "service", "service": "driveway"}, 14); s["service"] != "driveway" {
		t.Errorf("service road = %v", s)
	}
	if m := get("residential", map[string]string{"highway": "residential", "service": "driveway"}, 14); m["service"] != nil {
		t.Errorf("only service roads and rail carry a service: %v", m)
	}
}

func TestOtherLayersWriteTheirAttributes(t *testing.T) {
	one := func(layer, class string, geom orb.Geometry, tags map[string]string, g classify.Geometry, z int) map[string]any {
		kind := kindOf(t, layer, class)
		var blob []byte
		if tags != nil {
			blob = extrasBlob(t, tags, g)
		}
		return propsAt(t, attrSource{kinds: []uint8{kind}, attrs: []uint8{0}, names: []string{""}, geoms: []orb.Geometry{geom}, extras: [][]byte{blob}}, z)
	}
	if w := one("waterway", "stream", lineAt(13), map[string]string{"waterway": "stream", "name": "Mill Creek", "intermittent": "yes", "tunnel": "yes"}, classify.Line, 13); w["name"] != "Mill Creek" || w["intermittent"] != float64(1) || w["brunnel"] != "tunnel" {
		t.Errorf("waterway = %v", w)
	}
	if w := one("waterway", "stream", lineAt(13), nil, classify.Line, 13); w["intermittent"] != float64(0) {
		t.Errorf("a waterway is not intermittent by default: %v", w)
	}
	if p := one("park", "nature_reserve", polyAt(12), map[string]string{"leisure": "nature_reserve", "name": "Pine Woods"}, classify.Area, 12); p["name"] != "Pine Woods" {
		t.Errorf("park = %v", p)
	}
	if a := one("aeroway", "runway", lineAt(12), map[string]string{"aeroway": "runway", "ref": "09/27", "name": "ignored"}, classify.Line, 12); a["ref"] != "09/27" || a["name"] != nil {
		t.Errorf("aeroway = %v", a)
	}
	if b := one("building", "building", polyAt(14), map[string]string{"building": "yes", "height": "12.5", "min_height": "2"}, classify.Area, 14); b["render_height"] != 12.5 || b["render_min_height"] != float64(2) {
		t.Errorf("building = %v", b)
	}
	if b := one("building", "building", polyAt(14), nil, classify.Area, 14); b["render_height"] != classify.DefaultBuildingHeight || b["render_min_height"] != float64(0) {
		t.Errorf("a plain building has the default height: %v", b)
	}
	if w := one("water", "lake", polyAt(10), map[string]string{"natural": "water", "intermittent": "yes", "name": "Dry Lake"}, classify.Area, 10); w["intermittent"] != float64(1) || w["name"] != nil {
		t.Errorf("water = %v", w)
	}
}

// Below zoom 14 lines with the same attributes are merged. Roads that differ in an
// attribute that is written at that zoom must stay apart, and roads that differ
// only in one not yet written (surface below z12, or the name, which is not a
// transportation attribute) must merge.
func TestMergingFollowsTheAttributesWritten(t *testing.T) {
	kind := kindOf(t, "transportation", "residential")
	mk := func(tags map[string]string, z int) []byte {
		t.Helper()
		tags["highway"] = "residential"
		return extrasBlob(t, tags, classify.Line)
	}
	count := func(z int, a, b map[string]string) int {
		tx, ty := 1<<(z-1), 1<<(z-1)
		l1 := orb.LineString{inTile(z, tx, ty, 100, 100), inTile(z, tx, ty, 3000, 200)}
		l2 := orb.LineString{inTile(z, tx, ty, 100, 900), inTile(z, tx, ty, 3000, 1000)}
		src := attrSource{kinds: []uint8{kind, kind}, attrs: []uint8{0, 0}, names: []string{"", ""}, geoms: []orb.Geometry{l1, l2}, extras: [][]byte{mk(a, z), mk(b, z)}}
		raw := newEncoder().encode(src, z, tx, ty, []uint32{0, 1})
		return len(canon(t, raw)["transportation"])
	}
	if n := count(11, map[string]string{"surface": "asphalt"}, map[string]string{"surface": "gravel"}); n != 1 {
		t.Errorf("z11: roads differing only in surface (written from z12) = %d features, want 1", n)
	}
	if n := count(12, map[string]string{"surface": "asphalt"}, map[string]string{"surface": "gravel"}); n != 2 {
		t.Errorf("z12: paved and unpaved = %d features, want 2", n)
	}
	if n := count(11, map[string]string{"name": "A St"}, map[string]string{"name": "B St"}); n != 1 {
		t.Errorf("roads that differ only in name = %d features, want 1", n)
	}
	if n := count(11, map[string]string{"bridge": "yes"}, map[string]string{}); n != 2 {
		t.Errorf("a bridge and a plain road = %d features, want 2", n)
	}
}

func testVis() visibility {
	v := visibility{enabled: make([]bool, len(classify.Kinds)), kindMin: make([]int, len(classify.Kinds))}
	for i, k := range classify.Kinds {
		v.enabled[i], v.kindMin[i] = true, k.MinZoom
	}
	return v
}

func encodeVis(t *testing.T, vis visibility, src attrSource, z int, idx ...uint32) map[string][]any {
	t.Helper()
	enc := newEncoder()
	enc.vis = vis
	tx, ty := 1<<(z-1), 1<<(z-1)
	return canon(t, enc.encode(src, z, tx, ty, idx))
}

func roadSource(t *testing.T, class string, z int, tags ...map[string]string) attrSource {
	t.Helper()
	kind := kindOf(t, "transportation", class)
	src := attrSource{}
	for n, tg := range tags {
		tx, ty := 1<<(z-1), 1<<(z-1)
		y := 100 + float64(n)*900
		src.kinds = append(src.kinds, kind)
		src.attrs = append(src.attrs, 0)
		src.names = append(src.names, "")
		src.geoms = append(src.geoms, orb.LineString{inTile(z, tx, ty, 100, y), inTile(z, tx, ty, 3000, y+100)})
		var blob []byte
		if tg != nil {
			blob = extrasBlob(t, tg, classify.Line)
		}
		src.extras = append(src.extras, blob)
	}
	return src
}

func TestNamedRoadsGetALabelFeature(t *testing.T) {
	road := map[string]string{"highway": "primary", "name": "Main St", "ref": "US 1"}
	out := encodeVis(t, testVis(), roadSource(t, "primary", 14, road), 14, 0)
	if len(out["transportation"]) != 1 || len(out["transportation_name"]) != 1 {
		t.Fatalf("got %d road and %d label features", len(out["transportation"]), len(out["transportation_name"]))
	}
	feat := out["transportation_name"][0].([2]any)
	props := feat[1].(map[string]any)
	want := map[string]any{"class": "primary", "network": "road", "name": "Main St", "name:latin": "Main St", "ref": "US 1", "ref_length": float64(4)}
	for k, v := range want {
		if props[k] != v {
			t.Errorf("label %s = %v, want %v", k, props[k], v)
		}
	}
	if len(props) != len(want) {
		t.Errorf("label properties = %v", props)
	}
	// It is the road's own line.
	if got, want := feat[0], out["transportation"][0].([2]any)[0]; !geomEqual(got, want) {
		t.Errorf("label geometry %v differs from the road's %v", got, want)
	}
}

func geomEqual(a, b any) bool {
	x, ok1 := a.(orb.Geometry)
	y, ok2 := b.(orb.Geometry)
	return ok1 && ok2 && orb.Equal(x, y)
}

func TestLabelSubclassAndRailLabels(t *testing.T) {
	out := encodeVis(t, testVis(), roadSource(t, "residential", 14, map[string]string{"highway": "residential", "name": "Elm"}), 14, 0)
	p := out["transportation_name"][0].([2]any)[1].(map[string]any)
	if p["class"] != "minor" || p["subclass"] != "residential" || p["network"] != "road" {
		t.Errorf("minor road label = %v", p)
	}
	out = encodeVis(t, testVis(), roadSource(t, "rail", 14, map[string]string{"railway": "rail", "name": "Line"}), 14, 0)
	p = out["transportation_name"][0].([2]any)[1].(map[string]any)
	if p["class"] != "rail" || p["network"] != nil || p["subclass"] != nil || p["name"] != "Line" {
		t.Errorf("rail label = %v", p)
	}
}

func TestLabelsFollowTheirOwnZoomAndSwitch(t *testing.T) {
	road := map[string]string{"highway": "primary", "name": "Main St"}
	labels := func(vis visibility, z int, tags map[string]string) int {
		return len(encodeVis(t, vis, roadSource(t, "primary", z, tags), z, 0)["transportation_name"])
	}
	// Primary roads are labelled from zoom 10 (the road itself from 7).
	if n := labels(testVis(), 9, road); n != 0 {
		t.Errorf("z9: %d labels, want 0", n)
	}
	if n := labels(testVis(), 10, road); n != 1 {
		t.Errorf("z10: %d labels, want 1", n)
	}
	off := testVis()
	off.enabled[kindOf(t, "transportation_name", "primary")] = false
	if n := labels(off, 12, road); n != 0 {
		t.Errorf("label kind off: %d labels", n)
	}
	later := testVis()
	later.kindMin[kindOf(t, "transportation_name", "primary")] = 13
	if n := labels(later, 12, road); n != 0 {
		t.Errorf("label kind set to z13, at z12: %d labels", n)
	}
	if n := labels(testVis(), 12, map[string]string{"highway": "primary"}); n != 0 {
		t.Errorf("an unnamed road got a label")
	}
	if n := labels(testVis(), 12, map[string]string{"highway": "primary", "ref": "SR 5"}); n != 1 {
		t.Errorf("a numbered road gets a label: %d", n)
	}
	// The road is still there when its labels are off.
	if got := encodeVis(t, off, roadSource(t, "primary", 12, road), 12, 0); len(got["transportation"]) != 1 {
		t.Errorf("the road vanished with its label switched off")
	}
	// Without visibility (as in tests of the encoder alone) there are no labels.
	if got := newEncoder(); got.vis.kindMin != nil {
		t.Error("a new encoder should have no visibility")
	}
}

func TestClosedRoadsGetNoLabel(t *testing.T) {
	z := 14
	tx, ty := 1<<(z-1), 1<<(z-1)
	ring := orb.LineString{inTile(z, tx, ty, 500, 500), inTile(z, tx, ty, 2500, 500), inTile(z, tx, ty, 2500, 2500), inTile(z, tx, ty, 500, 2500), inTile(z, tx, ty, 500, 500)}
	src := attrSource{
		kinds: []uint8{kindOf(t, "transportation", "primary")}, attrs: []uint8{0}, names: []string{""},
		geoms:  []orb.Geometry{ring},
		extras: [][]byte{extrasBlob(t, map[string]string{"highway": "primary", "name": "Roundabout"}, classify.Line)},
	}
	out := encodeVis(t, testVis(), src, z, 0)
	if len(out["transportation"]) != 1 || len(out["transportation_name"]) != 0 {
		t.Errorf("closed road: %d road, %d label features", len(out["transportation"]), len(out["transportation_name"]))
	}
}

// Below zoom 14 the label lines of one name merge, so a long street made of many
// ways is one label feature; different names stay apart.
func TestLabelLinesMerge(t *testing.T) {
	a := map[string]string{"highway": "secondary", "name": "Oak Ave"}
	b := map[string]string{"highway": "secondary", "name": "Pine Rd"}
	out := encodeVis(t, testVis(), roadSource(t, "secondary", 12, a, a, b), 12, 0, 1, 2)
	if n := len(out["transportation_name"]); n != 2 {
		t.Errorf("%d label features, want 2 (Oak Ave merged, Pine Rd apart)", n)
	}
	if n := len(out["transportation"]); n != 1 {
		t.Errorf("%d road features, want 1: names are not road attributes", n)
	}
}

func pointAt(z int) orb.Geometry {
	tx, ty := 1<<(z-1), 1<<(z-1)
	return inTile(z, tx, ty, 2000, 2000)
}

func pointProps(t *testing.T, layer, class string, tags map[string]string, name string, z int) map[string]any {
	t.Helper()
	kind := kindOf(t, layer, class)
	blob, _ := classify.AppendExtras(nil, tags, classify.Point)
	return propsAt(t, attrSource{kinds: []uint8{kind}, attrs: []uint8{0}, names: []string{name}, geoms: []orb.Geometry{pointAt(z)}, extras: [][]byte{blob}}, z)
}

func TestPOIsAreWrittenWithTheirOwnClass(t *testing.T) {
	// The kind is the rank group (restaurants are "restaurant", pubs would be "other"),
	// the class written is the point's own.
	p := pointProps(t, "poi", "other", map[string]string{"amenity": "pub", "layer": "1", "indoor": "yes", "level": "2"}, "The Pub", 14)
	want := map[string]any{"class": "beer", "subclass": "pub", "rank": float64(25), "layer": float64(1), "indoor": true, "level": float64(2), "name": "The Pub", "name:latin": "The Pub"}
	for k, v := range want {
		if p[k] != v {
			t.Errorf("poi %s = %v (%T), want %v", k, p[k], p[k], v)
		}
	}
	if len(p) != len(want) {
		t.Errorf("poi = %v", p)
	}
	p = pointProps(t, "poi", "hospital", map[string]string{"amenity": "hospital"}, "", 12)
	if p["class"] != "hospital" || p["layer"] != float64(0) || p["indoor"] != false || p["name"] != nil || p["level"] != nil {
		t.Errorf("plain hospital = %v", p)
	}
}

func TestPlacePeakAerodromeAttributes(t *testing.T) {
	if p := pointProps(t, "place", "city", map[string]string{"place": "city", "population": "600000", "capital": "yes"}, "Metro", 8); p["rank"] != float64(2) || p["capital"] != float64(2) || p["class"] != "city" {
		t.Errorf("place = %v", p)
	}
	if p := pointProps(t, "place", "village", map[string]string{"place": "village"}, "V", 12); p["rank"] != nil || p["capital"] != nil {
		t.Errorf("a village has no rank: %v", p)
	}
	if p := pointProps(t, "mountain_peak", "peak", map[string]string{"natural": "peak", "ele": "1000.7"}, "Mt", 12); p["ele"] != float64(1000) || p["ele_ft"] != float64(3280) || p["rank"] != float64(1) {
		t.Errorf("peak = %v", p)
	}
	if p := pointProps(t, "aerodrome_label", "international", map[string]string{"aeroway": "aerodrome", "iata": "BHM", "icao": "KBHM", "ele": "200"}, "Airport", 11); p["iata"] != "BHM" || p["icao"] != "KBHM" || p["ele"] != float64(200) || p["class"] != "international" {
		t.Errorf("aerodrome = %v", p)
	}
	h := pointProps(t, "housenumber", "housenumber", map[string]string{"addr:housenumber": "12"}, "12", 14)
	if h["housenumber"] != "12" || len(h) != 1 {
		t.Errorf("housenumber = %v", h)
	}
}

func TestNamedWaterwaysGetANameLabel(t *testing.T) {
	mk := func(class string, z int, tags map[string]string) map[string][]any {
		kind := kindOf(t, "waterway", class)
		tx, ty := 1<<(z-1), 1<<(z-1)
		src := attrSource{
			kinds: []uint8{kind}, attrs: []uint8{0}, names: []string{""},
			geoms:  []orb.Geometry{orb.LineString{inTile(z, tx, ty, 100, 100), inTile(z, tx, ty, 3000, 3200)}},
			extras: [][]byte{extrasBlob(t, tags, classify.Line)},
		}
		return encodeVis(t, testVis(), src, z, 0)
	}
	out := mk("river", 14, map[string]string{"waterway": "river", "name": "Big River", "ref": "ignored"})
	if len(out["waterway"]) != 1 || len(out["water_name"]) != 1 {
		t.Fatalf("%d waterway and %d water_name features", len(out["waterway"]), len(out["water_name"]))
	}
	p := out["water_name"][0].([2]any)[1].(map[string]any)
	if p["class"] != "river" || p["name"] != "Big River" || p["name:latin"] != "Big River" || len(p) != 3 {
		t.Errorf("water_name = %v", p)
	}
	if got := mk("stream", 13, map[string]string{"waterway": "stream", "name": "Creek"}); len(got["water_name"]) != 0 {
		t.Errorf("labels start at zoom 14, got %d at 13", len(got["water_name"]))
	}
	if got := mk("stream", 14, map[string]string{"waterway": "stream", "ref": "only a ref"}); len(got["water_name"]) != 0 {
		t.Errorf("an unnamed stream got a label")
	}
	if got := mk("drain", 14, map[string]string{"waterway": "drain", "name": "Drain 4"}); len(got["water_name"]) != 1 {
		t.Errorf("drain labels = %d", len(got["water_name"]))
	}
}

func TestClasslessPOIsHaveARankAndNoClass(t *testing.T) {
	for kind, rank := range map[string]float64{"building_name": 25, "area_name": 6} {
		k, ok := classify.KindIndex("poi", kind)
		if !ok {
			t.Fatalf("no poi/%s", kind)
		}
		blob, _ := classify.AppendExtras(nil, map[string]string{"building": "yes", "name": "X"}, classify.Area)
		src := attrSource{kinds: []uint8{k}, attrs: []uint8{0}, names: []string{"X"}, geoms: []orb.Geometry{pointAt(14)}, extras: [][]byte{blob}}
		p := propsAt(t, src, 14)
		if p["rank"] != rank || p["name"] != "X" || p["class"] != nil || p["layer"] != nil || p["indoor"] != nil {
			t.Errorf("%s = %v", kind, p)
		}
	}
}

func TestBoundaryHasLevelAndDisputedOnly(t *testing.T) {
	k, _ := classify.KindIndex("boundary", "state")
	z := 8
	tx, ty := 1<<(z-1), 1<<(z-1)
	for _, c := range []struct {
		extras   []byte
		disputed float64
	}{{nil, 0}, {classify.DisputedExtras(), 1}} {
		src := attrSource{kinds: []uint8{k}, attrs: []uint8{4}, names: []string{""}, geoms: []orb.Geometry{orb.LineString{inTile(z, tx, ty, 100, 100), inTile(z, tx, ty, 3000, 3200)}}, extras: [][]byte{c.extras}}
		p := propsAt(t, src, z)
		if p["admin_level"] != float64(4) || p["disputed"] != c.disputed || len(p) != 2 {
			t.Errorf("boundary = %v", p)
		}
	}
}

// Points of a layer with the same attributes become one multipoint feature,
// as tilemaker's combine_points does; named ones stay apart.
func TestPointsWithTheSameAttributesMerge(t *testing.T) {
	z := 14
	tx, ty := 1<<(z-1), 1<<(z-1)
	kind := kindOf(t, "poi", "parking")
	blob, _ := classify.AppendExtras(nil, map[string]string{"amenity": "parking"}, classify.Point)
	pt := func(u, v float64) orb.Geometry { return inTile(z, tx, ty, u, v) }
	named, _ := classify.AppendExtras(nil, map[string]string{"amenity": "parking", "name": "P1"}, classify.Point)
	src := attrSource{
		kinds:  []uint8{kind, kind, kind, kind},
		attrs:  []uint8{0, 0, 0, 0},
		names:  []string{"", "", "", "P1"},
		geoms:  []orb.Geometry{pt(100, 100), pt(900, 400), pt(2000, 3000), pt(500, 500)},
		extras: [][]byte{blob, blob, blob, named},
	}
	out := encodeVis(t, testVis(), src, z, 0, 1, 2, 3)["poi"]
	if len(out) != 2 {
		t.Fatalf("%d poi features, want 2 (one multipoint, one named)", len(out))
	}
	counts := map[int]int{}
	for _, f := range out {
		switch g := f.([2]any)[0].(type) {
		case orb.MultiPoint:
			counts[len(g)]++
		case orb.Point:
			counts[1]++
		}
	}
	if counts[3] != 1 || counts[1] != 1 {
		t.Errorf("parts per feature = %v, want one of 3 and one of 1", counts)
	}
}

func TestProtectedAreaClassIsItsProtectionTitle(t *testing.T) {
	kind := kindOf(t, "park", "protected_area")
	mk := func(tags map[string]string) map[string]any {
		blob, _ := classify.AppendExtras(nil, tags, classify.Area)
		src := attrSource{kinds: []uint8{kind}, attrs: []uint8{0}, names: []string{""}, geoms: []orb.Geometry{polyAt(12)}, extras: [][]byte{blob}}
		return propsAt(t, src, 12)
	}
	if p := mk(map[string]string{"boundary": "protected_area", "protection_title": "National Wildlife Refuge", "name": "Swamp"}); p["class"] != "national_wildlife_refuge" || p["name"] != "Swamp" {
		t.Errorf("titled = %v", p)
	}
	if p := mk(map[string]string{"boundary": "protected_area"}); p["class"] != nil {
		t.Errorf("a protected area with no title has no class: %v", p)
	}
}
