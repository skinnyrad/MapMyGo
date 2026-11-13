package classify

import "testing"

func TestPOIClassSubclassRank(t *testing.T) {
	for _, c := range []struct {
		tags       map[string]string
		class, sub string
		rank       int
		ok         bool
	}{
		{map[string]string{"amenity": "hospital"}, "hospital", "hospital", 1, true},
		{map[string]string{"amenity": "clinic"}, "hospital", "clinic", 1, true},
		{map[string]string{"amenity": "restaurant"}, "restaurant", "restaurant", 25, true},
		{map[string]string{"amenity": "pub"}, "beer", "pub", 25, true},
		{map[string]string{"highway": "bus_stop"}, "bus", "bus_stop", 3, true},
		{map[string]string{"railway": "station"}, "railway", "station", 2, true},
		{map[string]string{"tourism": "viewpoint"}, "attraction", "viewpoint", 4, true},
		{map[string]string{"shop": "bakery"}, "shop", "bakery", 18, true},
		{map[string]string{"shop": "supermarket"}, "grocery", "supermarket", 19, true},
		{map[string]string{"shop": "unheard_of"}, "shop", "unheard_of", 18, true}, // catch-all
		{map[string]string{"office": "novel"}, "office", "novel", 22, true},
		{map[string]string{"amenity": "place_of_worship", "religion": "christian"}, "place_of_worship", "christian", 25, true},
		{map[string]string{"tourism": "information", "information": "board"}, "information", "board", 25, true},
		{map[string]string{"leisure": "pitch", "sport": "soccer"}, "pitch", "soccer", 25, true},
		{map[string]string{"leisure": "park"}, "park", "park", 13, true},
		{map[string]string{"amenity": "bench"}, "", "", 0, false},
		{map[string]string{"name": "Nothing"}, "", "", 0, false},
	} {
		class, sub, rank, ok := POI(c.tags)
		if class != c.class || sub != c.sub || rank != c.rank || ok != c.ok {
			t.Errorf("%v: got %q %q %d %v, want %q %q %d %v", c.tags, class, sub, rank, ok, c.class, c.sub, c.rank, c.ok)
		}
	}
}

func TestPOIKindsGroupByRank(t *testing.T) {
	name := func(tags map[string]string) string {
		ms := ClassifyAll(tags, Point)
		if len(ms) != 1 {
			t.Fatalf("%v: %d matches", tags, len(ms))
		}
		k := Kinds[ms[0].Kind]
		return k.Layer + "/" + k.Name()
	}
	for tags, want := range map[string]string{
		"amenity=hospital":        "poi/hospital",
		"highway=bus_stop":        "poi/bus",
		"amenity=restaurant":      "poi/restaurant",
		"amenity=bicycle_parking": "poi/other",
		"shop=bakery":             "poi/shop",
	} {
		k, v, _ := cut(tags)
		if got := name(map[string]string{k: v}); got != want {
			t.Errorf("%s: kind %s, want %s", tags, got, want)
		}
	}
	// Hospitals, stations, bus stops and attractions start at zoom 12; the rest at 14.
	for _, k := range Kinds {
		if k.Layer != "poi" {
			continue
		}
		want := 14
		switch k.Name() {
		case "hospital", "railway", "bus", "attraction":
			want = 12
		}
		if k.MinZoom != want {
			t.Errorf("poi/%s starts at %d, want %d", k.Name(), k.MinZoom, want)
		}
	}
}

func cut(s string) (string, string, bool) {
	for i := range s {
		if s[i] == '=' {
			return s[:i], s[i+1:], true
		}
	}
	return s, "", false
}

func TestClassifyAllForNodes(t *testing.T) {
	names := func(tags map[string]string, g Geometry) []string {
		var out []string
		for _, m := range ClassifyAll(tags, g) {
			k := Kinds[m.Kind]
			out = append(out, k.Layer+"/"+k.Name())
		}
		return out
	}
	eq := func(got, want []string) bool {
		if len(got) != len(want) {
			return false
		}
		for i := range got {
			if got[i] != want[i] {
				return false
			}
		}
		return true
	}
	if got := names(map[string]string{"aeroway": "aerodrome", "aerodrome": "public", "addr:housenumber": "1", "amenity": "school"}, Point); !eq(got, []string{"aerodrome_label/public", "housenumber/housenumber", "poi/school"}) {
		t.Errorf("node = %v", got)
	}
	// A place is only a place.
	if got := names(map[string]string{"place": "village", "amenity": "school", "addr:housenumber": "1"}, Point); !eq(got, []string{"place/village"}) {
		t.Errorf("place = %v", got)
	}
	if got := names(map[string]string{"natural": "bay"}, Point); !eq(got, []string{"water_name/bay"}) {
		t.Errorf("bay = %v", got)
	}
	if got := names(map[string]string{"natural": "peak", "amenity": "restaurant"}, Point); !eq(got, []string{"poi/restaurant", "mountain_peak/peak"}) {
		t.Errorf("peak = %v", got)
	}
	if got := names(map[string]string{"disused": "yes", "amenity": "school"}, Point); len(got) != 0 {
		t.Errorf("disused = %v", got)
	}
}

func TestClassifyAllForWays(t *testing.T) {
	var got []string
	for _, m := range ClassifyAll(map[string]string{"building": "yes", "addr:housenumber": "5", "shop": "bakery"}, Area) {
		k := Kinds[m.Kind]
		got = append(got, k.Layer+"/"+k.Name())
	}
	want := []string{"building/building", "housenumber/housenumber", "poi/shop"}
	if len(got) != 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Errorf("building = %v, want %v", got, want)
	}
	lake := func(tags map[string]string) []string {
		var out []string
		for _, m := range ClassifyAll(tags, Area) {
			k := Kinds[m.Kind]
			out = append(out, k.Layer+"/"+k.Name())
		}
		return out
	}
	if g := lake(map[string]string{"natural": "water", "name": "Mere"}); len(g) != 2 || g[1] != "water_name/lake" {
		t.Errorf("named lake = %v", g)
	}
	if g := lake(map[string]string{"natural": "water"}); len(g) != 1 {
		t.Errorf("unnamed lake = %v", g)
	}
	if g := lake(map[string]string{"natural": "water", "water": "basin", "name": "Basin"}); len(g) != 1 {
		t.Errorf("a named basin has no name label: %v", g)
	}
	if g := lake(map[string]string{"natural": "water", "leisure": "swimming_pool"}); len(g) != 1 {
		t.Errorf("water has no POI: %v", g)
	}
	// A line is not a polygon: no lake name.
	for _, m := range ClassifyAll(map[string]string{"natural": "water", "name": "x"}, Line) {
		if Kinds[m.Kind].Layer == "water_name" {
			t.Error("a line got a lake name")
		}
	}
}

func TestPlaceRank(t *testing.T) {
	for _, c := range []struct {
		place   string
		pop     float64
		capital int
		want    int
	}{
		{"city", 4e6, 0, 1}, {"city", 1.5e6, 0, 2}, {"city", 600000, 0, 3}, {"city", 300000, 0, 4},
		{"city", 150000, 0, 5}, {"city", 80000, 0, 6}, {"city", 60000, 0, 7}, {"city", 30000, 0, 8},
		{"city", 15000, 0, 9}, {"city", 5000, 0, 10}, {"town", 5000, 0, 10},
		{"village", 5000, 0, 0}, {"suburb", 100, 0, 0},
		{"city", 2e6, 2, 1}, {"city", 200000, 2, 2}, {"town", 200000, 2, 5}, {"village", 200000, 2, 7},
	} {
		if got := placeRank(c.place, c.pop, c.capital); got != c.want {
			t.Errorf("placeRank(%s, %v, %d) = %d, want %d", c.place, c.pop, c.capital, got, c.want)
		}
	}
	for in, want := range map[string]int{"yes": 2, "4": 4, "no": 0, "": 0, "0": 0} {
		if got := capitalLevel(in); got != want {
			t.Errorf("capitalLevel(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestNamedAreasGetAClasslessPOI(t *testing.T) {
	kinds := func(tags map[string]string, g Geometry) []string {
		var out []string
		for _, m := range ClassifyAll(tags, g) {
			k := Kinds[m.Kind]
			out = append(out, k.Layer+"/"+k.Name())
		}
		return out
	}
	has := func(got []string, want string) bool {
		for _, g := range got {
			if g == want {
				return true
			}
		}
		return false
	}
	if g := kinds(map[string]string{"building": "yes", "name": "Town Hall Annex"}, Area); !has(g, "poi/building_name") {
		t.Errorf("named building = %v", g)
	}
	if g := kinds(map[string]string{"landuse": "forest", "name": "Pine Forest"}, Area); !has(g, "poi/area_name") {
		t.Errorf("named forest = %v", g)
	}
	if g := kinds(map[string]string{"landuse": "cemetery", "name": "Hill"}, Area); has(g, "poi/area_name") || !has(g, "poi/cemetery") {
		t.Errorf("a cemetery is already a POI: %v", g)
	}
	if g := kinds(map[string]string{"building": "yes"}, Area); has(g, "poi/building_name") {
		t.Errorf("an unnamed building got a name point: %v", g)
	}
	if g := kinds(map[string]string{"building": "yes", "name": "Shop", "shop": "bakery"}, Area); has(g, "poi/building_name") || !has(g, "poi/shop") {
		t.Errorf("a shop building = %v", g)
	}
	if g := kinds(map[string]string{"natural": "water", "name": "Mere"}, Area); has(g, "poi/area_name") {
		t.Errorf("water is named in water_name, not poi: %v", g)
	}
	if g := kinds(map[string]string{"name": "Somewhere"}, Area); len(g) != 0 {
		t.Errorf("a name alone is nothing: %v", g)
	}
}
