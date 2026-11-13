package classify

import "testing"

func kindName(t *testing.T, tags map[string]string, g Geometry) string {
	t.Helper()
	m, ok := Classify(tags, g)
	if !ok {
		return ""
	}
	k := Kinds[m.Kind]
	return k.Layer + "/" + k.Class
}

func TestRoads(t *testing.T) {
	cases := map[string]string{
		"motorway":      "transportation/motorway",
		"motorway_link": "transportation/motorway",
		"residential":   "transportation/minor",
		"footway":       "transportation/path",
	}
	for hw, want := range cases {
		if got := kindName(t, map[string]string{"highway": hw}, Line); got != want {
			t.Errorf("highway=%s: got %q want %q", hw, got, want)
		}
	}
	if got := kindName(t, map[string]string{"highway": "motorway"}, Area); got != "" {
		t.Errorf("a road should not classify as an area, got %q", got)
	}
}

func TestAreasNeedClosedGeometry(t *testing.T) {
	tags := map[string]string{"building": "yes"}
	if got := kindName(t, tags, Area); got != "building/building" {
		t.Errorf("building area: got %q", got)
	}
	if got := kindName(t, tags, Line); got != "" {
		t.Errorf("building should not be a line, got %q", got)
	}
	if got := kindName(t, map[string]string{"building": "no"}, Area); got != "" {
		t.Errorf("building=no should not classify, got %q", got)
	}
}

func TestLandcoverAndLanduse(t *testing.T) {
	cases := []struct {
		tags map[string]string
		want string
	}{
		{map[string]string{"natural": "wood"}, "landcover/wood"},
		{map[string]string{"landuse": "forest"}, "landcover/wood"},
		{map[string]string{"landuse": "residential"}, "landuse/residential"},
		{map[string]string{"leisure": "park"}, "landcover/grass"}, // as in tilemaker: only nature reserves and protected areas are the park layer
		{map[string]string{"leisure": "nature_reserve"}, "park/nature_reserve"},
		{map[string]string{"boundary": "national_park"}, "park/national_park"},
		{map[string]string{"natural": "water"}, "water/lake"},
		{map[string]string{"waterway": "riverbank"}, "water/river"},
	}
	for _, c := range cases {
		if got := kindName(t, c.tags, Area); got != c.want {
			t.Errorf("%v: got %q want %q", c.tags, got, c.want)
		}
	}
}

func TestPlaceNodes(t *testing.T) {
	if got := kindName(t, map[string]string{"place": "town"}, Point); got != "place/town" {
		t.Errorf("town node: got %q", got)
	}
	if got := kindName(t, map[string]string{"place": "square"}, Point); got != "" {
		t.Errorf("unsupported place should not classify, got %q", got)
	}
}

func TestAdminLevelBoundaries(t *testing.T) {
	for level, want := range map[uint8]string{0: "country", 2: "country", 3: "state", 4: "state", 5: "region", 6: "region", 7: "district", 8: "local", 11: "local", 255: "local"} {
		k := Kinds[BoundaryKind(level)]
		if k.Layer != "boundary" || k.Name() != want || k.Class != "" {
			t.Errorf("admin %d = %+v, want boundary/%s", level, k, want)
		}
	}
	// Tilemaker's zooms: country 0, state 3, then 8, 10 and 12.
	for name, zoom := range map[string]int{"country": 0, "state": 3, "region": 8, "district": 10, "local": 12} {
		i, _ := KindIndex("boundary", name)
		if Kinds[i].MinZoom != zoom {
			t.Errorf("boundary/%s starts at %d, want %d", name, Kinds[i].MinZoom, zoom)
		}
	}
	for v, want := range map[string]uint8{"4": 4, "": 11, "abc": 11, "-1": 11, "300": 255, "2": 2} {
		if got := AdminLevel(v); got != want {
			t.Errorf("AdminLevel(%q) = %d, want %d", v, got, want)
		}
	}
	// Boundary lines come from relations and the reader, not from a way's tags.
	if ms := ClassifyAll(map[string]string{"boundary": "administrative", "admin_level": "4"}, Line); len(ms) != 0 {
		t.Errorf("a way's boundary tags classified as %v", ms)
	}
}

// Each road is its own kind, with tilemaker's zoom, but is written with
// OpenMapTiles' class: a motorway_link is class motorway.
func TestRoadValuesAreKindsOfTheirOwn(t *testing.T) {
	for _, tc := range []struct {
		highway string
		kind    string // the kind's name
		class   string // what is written to the tile
		zoom    int
	}{
		{"motorway", "motorway", "motorway", 4},
		{"motorway_link", "motorway_link", "motorway", 9},
		{"trunk", "trunk", "trunk", 5},
		{"trunk_link", "trunk_link", "trunk", 9},
		{"primary", "primary", "primary", 7},
		{"primary_link", "primary_link", "primary", 10},
		{"secondary", "secondary", "secondary", 9},
		{"secondary_link", "secondary_link", "secondary", 10},
		{"tertiary", "tertiary", "tertiary", 11},
		{"tertiary_link", "tertiary_link", "tertiary", 11},
		{"unclassified", "unclassified", "minor", 12},
		{"residential", "residential", "minor", 12},
		{"living_street", "living_street", "minor", 12},
		{"road", "road", "minor", 12},
		{"service", "service", "service", 13},
		{"track", "track", "track", 13},
		{"footway", "footway", "path", 14},
		{"cycleway", "cycleway", "path", 14},
		{"path", "path", "path", 14},
		{"steps", "steps", "path", 14},
		{"pedestrian", "pedestrian", "path", 14},
		{"busway", "busway", "busway", 11},
		{"raceway", "raceway", "raceway", 12},
	} {
		m, ok := Classify(map[string]string{"highway": tc.highway}, Line)
		if !ok {
			t.Errorf("highway=%s is not classified", tc.highway)
			continue
		}
		k := Kinds[m.Kind]
		if k.Layer != "transportation" || k.Name() != tc.kind || k.Class != tc.class || k.MinZoom != tc.zoom {
			t.Errorf("highway=%s -> %s/%s class %s z%d, want %s class %s z%d",
				tc.highway, k.Layer, k.Name(), k.Class, k.MinZoom, tc.kind, tc.class, tc.zoom)
		}
	}
	// A highway value tilemaker does not draw, and one that is not a road at all.
	for _, h := range []string{"proposed", "construction", "bus_stop", "street_lamp", ""} {
		if _, ok := Classify(map[string]string{"highway": h}, Line); ok && h != "" {
			t.Errorf("highway=%s should not be classified", h)
		}
	}
}

func TestRailwaysPickTheirKindFromTheirTags(t *testing.T) {
	for _, tc := range []struct {
		tags  map[string]string
		kind  string
		class string
		zoom  int
	}{
		{map[string]string{"railway": "rail"}, "rail", "rail", 10},
		{map[string]string{"railway": "rail", "usage": "main"}, "rail_main", "rail", 8},
		{map[string]string{"railway": "rail", "usage": "branch"}, "rail", "rail", 10},
		{map[string]string{"railway": "rail", "service": "yard"}, "rail_service", "rail", 14},
		{map[string]string{"railway": "rail", "usage": "main", "service": "siding"}, "rail_service", "rail", 14},
		{map[string]string{"railway": "narrow_gauge"}, "narrow_gauge", "rail", 10},
		{map[string]string{"railway": "light_rail"}, "light_rail", "transit", 11},
		{map[string]string{"railway": "subway"}, "subway", "transit", 14},
		{map[string]string{"railway": "tram"}, "tram", "transit", 14},
		{map[string]string{"route": "ferry"}, "ferry", "ferry", 9},
		{map[string]string{"highway": "shipway"}, "ferry", "ferry", 9},
	} {
		m, ok := Classify(tc.tags, Line)
		if !ok {
			t.Errorf("%v is not classified", tc.tags)
			continue
		}
		k := Kinds[m.Kind]
		if k.Name() != tc.kind || k.Class != tc.class || k.MinZoom != tc.zoom {
			t.Errorf("%v -> %s class %s z%d, want %s class %s z%d", tc.tags, k.Name(), k.Class, k.MinZoom, tc.kind, tc.class, tc.zoom)
		}
	}
	if _, ok := Classify(map[string]string{"railway": "abandoned"}, Line); ok {
		t.Error("an abandoned railway should not be classified")
	}
}

func TestKindNamesAreUniqueWithinALayer(t *testing.T) {
	seen := map[[2]string]bool{}
	for _, k := range Kinds {
		key := [2]string{k.Layer, k.Name()}
		if seen[key] {
			t.Errorf("two kinds are called %s/%s: the configuration could not tell them apart", k.Layer, k.Name())
		}
		seen[key] = true
	}
}

func TestKindIndexFindsByNameThenByClass(t *testing.T) {
	i, ok := KindIndex("transportation", "motorway_link")
	if !ok || Kinds[i].MinZoom != 9 {
		t.Errorf("by name: %v %v", i, ok)
	}
	// "minor" is a class, not a name: it finds the first kind written with it.
	i, ok = KindIndex("transportation", "minor")
	if !ok || Kinds[i].Class != "minor" {
		t.Errorf("by class: %v %v", i, ok)
	}
	if _, ok := KindIndex("transportation", "nonsense"); ok {
		t.Error("an unknown name was found")
	}
}

// Every value the classifier can produce must have a kind in the table. A value
// without one would fail the lookup in Classify and its features would silently
// disappear, so check every value the lookup tables name.
func TestEveryClassifiedValueHasAKind(t *testing.T) {
	has := func(layer, nm string, geom Geometry) {
		t.Helper()
		i, ok := index[[2]string{layer, nm}]
		if !ok {
			t.Errorf("no kind %s/%s", layer, nm)
			return
		}
		if Kinds[i].Geom != geom {
			t.Errorf("kind %s/%s has geometry %v, want %v", layer, nm, Kinds[i].Geom, geom)
		}
	}
	for v, class := range landcoverClass {
		has("landcover", v, Area)
		i := index[[2]string{"landcover", v}]
		if Kinds[i].Class != class {
			t.Errorf("landcover %s has class %s, want %s", v, Kinds[i].Class, class)
		}
	}
	for v := range landuseValues {
		has("landuse", v, Area)
		if i := index[[2]string{"landuse", v}]; Kinds[i].Class != v {
			t.Errorf("landuse %s is written with class %s: tilemaker uses the value", v, Kinds[i].Class)
		}
	}
	for _, v := range []string{"continent", "country", "state", "province", "city", "borough", "suburb", "quarter",
		"hamlet", "island", "neighbourhood", "isolated_dwelling", "locality", "town", "town_large", "village", "village_large"} {
		has("place", v, Point)
	}
	for _, v := range []string{"lake", "river", "pond", "dock", "swimming_pool", "ocean"} {
		has("water", v, Area)
	}
	for v := range aerodromeValues {
		has("aerodrome_label", v, Point)
	}
	has("aerodrome_label", "other", Point)
	for _, v := range []string{"river", "canal", "stream", "drain", "ditch"} {
		has("waterway", v, Line)
	}
}

func TestPlacesUseTilemakersZoomsAndPopulationTiers(t *testing.T) {
	for _, tc := range []struct {
		tags map[string]string
		kind string
		zoom int
	}{
		{map[string]string{"place": "city"}, "city", 5},
		{map[string]string{"place": "town"}, "town", 8},
		{map[string]string{"place": "town", "population": "8001"}, "town_large", 7},
		{map[string]string{"place": "town", "population": "8000"}, "town", 8},
		{map[string]string{"place": "town", "population": "many"}, "town", 8},
		{map[string]string{"place": "village"}, "village", 10},
		{map[string]string{"place": "village", "population": "2500"}, "village_large", 9},
		{map[string]string{"place": "hamlet"}, "hamlet", 12},
		{map[string]string{"place": "suburb"}, "suburb", 11},
		{map[string]string{"place": "country"}, "country", 3},
		{map[string]string{"place": "isolated_dwelling"}, "isolated_dwelling", 13},
	} {
		m, ok := Classify(tc.tags, Point)
		if !ok {
			t.Errorf("%v is not classified", tc.tags)
			continue
		}
		k := Kinds[m.Kind]
		if k.Layer != "place" || k.Name() != tc.kind || k.MinZoom != tc.zoom {
			t.Errorf("%v -> %s/%s z%d, want %s z%d", tc.tags, k.Layer, k.Name(), k.MinZoom, tc.kind, tc.zoom)
		}
	}
	// A large town is written with the class town.
	m, _ := Classify(map[string]string{"place": "town", "population": "20000"}, Point)
	if Kinds[m.Kind].Class != "town" {
		t.Errorf("class of a large town = %s", Kinds[m.Kind].Class)
	}
}

func TestLandLookupOrderFollowsTilemaker(t *testing.T) {
	for _, tc := range []struct {
		tags map[string]string
		want string
	}{
		{map[string]string{"landuse": "field"}, "landcover/farmland"},
		{map[string]string{"landuse": "meadow", "meadow": "agricultural"}, "landcover/farmland"},
		{map[string]string{"landuse": "meadow"}, "landcover/grass"},
		{map[string]string{"leisure": "pitch"}, "landuse/pitch"},
		{map[string]string{"amenity": "school"}, "landuse/school"},
		{map[string]string{"tourism": "zoo"}, "landuse/zoo"},
		{map[string]string{"waterway": "dam"}, "building/building"}, // and landuse/dam, see TestAreasAreEverythingTheyAre
		// landuse is set, so amenity is never looked at.
		{map[string]string{"landuse": "unknownthing", "amenity": "school"}, ""},
		// natural=water is water, not land cover, even with a landuse tag.
		{map[string]string{"natural": "water", "landuse": "forest"}, "water/lake"},
		{map[string]string{"natural": "water", "water": "pond"}, "water/pond"},
		{map[string]string{"natural": "water", "water": "river"}, "water/river"},
		{map[string]string{"leisure": "swimming_pool"}, "water/swimming_pool"},
		{map[string]string{"natural": "water", "covered": "yes"}, ""},
		{map[string]string{"landuse": "reservoir"}, "water/lake"},
		{map[string]string{"landuse": "salt_pond"}, "water/pond"},
		{map[string]string{"waterway": "dock"}, "water/dock"},
		{map[string]string{"aeroway": "terminal"}, "building/building"},
		{map[string]string{"aeroway": "apron"}, "aeroway/apron"},
	} {
		got := ""
		if m, ok := Classify(tc.tags, Area); ok {
			got = Kinds[m.Kind].Layer + "/" + Kinds[m.Kind].Class
			if Kinds[m.Kind].Value != "" {
				got = Kinds[m.Kind].Layer + "/" + Kinds[m.Kind].Class
			}
		}
		if got != tc.want {
			t.Errorf("%v: got %q want %q", tc.tags, got, tc.want)
		}
	}
	// Disused things and proposed roads are not drawn.
	if _, ok := Classify(map[string]string{"building": "yes", "disused": "yes"}, Area); ok {
		t.Error("a disused building was classified")
	}
	if _, ok := Classify(map[string]string{"highway": "proposed"}, Line); ok {
		t.Error("a proposed road was classified")
	}
}

func TestPeaksVolcanoesAndAerodromes(t *testing.T) {
	for _, tc := range []struct {
		tags map[string]string
		want string
	}{
		{map[string]string{"natural": "peak"}, "mountain_peak/peak"},
		{map[string]string{"natural": "volcano"}, "mountain_peak/volcano"},
		{map[string]string{"aeroway": "aerodrome", "aerodrome": "international"}, "aerodrome_label/international"},
		{map[string]string{"aeroway": "aerodrome", "aerodrome": "gliding"}, "aerodrome_label/other"},
		{map[string]string{"aeroway": "aerodrome"}, "aerodrome_label/other"},
	} {
		if got := kindName(t, tc.tags, Point); got != tc.want {
			t.Errorf("%v: got %q want %q", tc.tags, got, tc.want)
		}
	}
	for _, v := range []string{"drain", "ditch"} {
		if got := kindName(t, map[string]string{"waterway": v}, Line); got != "waterway/"+v {
			t.Errorf("waterway=%s: got %q", v, got)
		}
	}
}

// One element can be several polygons, in tilemaker's order: a library building is
// a building and a landuse, woodland that is a national park is landcover and a
// park, and water stops the list.
func TestAreasAreEverythingTheyAre(t *testing.T) {
	list := func(tags map[string]string) []string {
		var out []string
		for _, m := range ClassifyAll(tags, Area) {
			k := Kinds[m.Kind]
			if k.Geom == Point {
				continue
			}
			out = append(out, k.Layer+"/"+k.Name())
		}
		return out
	}
	for _, tc := range []struct {
		tags map[string]string
		want []string
	}{
		{map[string]string{"building": "yes", "amenity": "library"}, []string{"building/building", "landuse/library"}},
		{map[string]string{"waterway": "dam"}, []string{"building/building", "landuse/dam"}},
		{map[string]string{"building": "yes", "waterway": "dam"}, []string{"building/building", "landuse/dam"}},
		{map[string]string{"natural": "wood", "boundary": "national_park"}, []string{"landcover/wood", "park/national_park"}},
		{map[string]string{"landuse": "residential", "leisure": "nature_reserve"}, []string{"landuse/residential", "park/nature_reserve"}},
		{map[string]string{"building": "yes", "natural": "water"}, []string{"building/building", "water/lake"}},
		{map[string]string{"natural": "water", "boundary": "protected_area"}, []string{"water/lake"}},
		{map[string]string{"aeroway": "aerodrome", "landuse": "military"}, []string{"aeroway/aerodrome", "landuse/military"}},
		{map[string]string{"building": "no"}, nil},
	} {
		got := list(tc.tags)
		if len(got) != len(tc.want) {
			t.Errorf("%v = %v, want %v", tc.tags, got, tc.want)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("%v = %v, want %v", tc.tags, got, tc.want)
				break
			}
		}
	}
	// A national forest of the Forest Service is left out altogether.
	nf := map[string]string{"boundary": "protected_area", "protection_title": "National Forest", "operator": "United States Forest Service", "landuse": "forest"}
	if got := ClassifyAll(nf, Area); len(got) != 0 {
		t.Errorf("a national forest = %v", got)
	}
	nf["operator"] = "State"
	if got := list(nf); len(got) != 2 {
		t.Errorf("another operator's protected forest = %v", got)
	}
}

func TestEveryAerowayValueIsWritten(t *testing.T) {
	name := func(tags map[string]string, g Geometry) string {
		for _, m := range ClassifyAll(tags, g) {
			if k := Kinds[m.Kind]; k.Layer == "aeroway" {
				if k.Geom != g {
					t.Errorf("%v: kind %s has geometry %v, want %v", tags, k.Name(), k.Geom, g)
				}
				return k.Class + "|" + k.Name()
			}
		}
		return ""
	}
	for _, tc := range []struct {
		v    string
		g    Geometry
		want string
	}{
		{"runway", Line, "runway|runway"}, {"runway", Area, "runway|runway_area"},
		{"taxilane", Line, "taxilane|taxilane"}, {"stopway", Line, "stopway|stopway"},
		{"parking_position", Line, "parking_position|parking_position"}, {"jet_bridge", Line, "jet_bridge|jet_bridge"},
		{"hangar", Area, "hangar|hangar"}, {"heliport", Area, "heliport|heliport"},
		{"aerodrome", Area, "aerodrome|aerodrome"}, {"apron", Area, "apron|apron"},
		{"taxiway", Area, "taxiway|taxiway_area"}, {"airstrip", Line, "airstrip|airstrip"},
		{"hangar", Line, ""}, {"windsock", Area, ""},
	} {
		if got := name(map[string]string{"aeroway": tc.v}, tc.g); got != tc.want {
			t.Errorf("aeroway=%s as %v = %q, want %q", tc.v, tc.g, got, tc.want)
		}
	}
}
