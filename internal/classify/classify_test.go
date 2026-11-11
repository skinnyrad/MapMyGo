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
		{map[string]string{"leisure": "park"}, "park/park"},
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
	if got := kindName(t, map[string]string{"place": "continent"}, Point); got != "" {
		t.Errorf("unsupported place should not classify, got %q", got)
	}
}

func TestAdminLevelBoundaries(t *testing.T) {
	m, ok := Classify(map[string]string{"boundary": "administrative", "admin_level": "4"}, Line)
	if !ok || Kinds[m.Kind].Class != "state" || m.Attr != 4 {
		t.Fatalf("admin 4 = %+v, %v", m, ok)
	}
	if got := kindName(t, map[string]string{"boundary": "administrative", "admin_level": "2"}, Line); got != "boundary/country" {
		t.Errorf("admin 2: got %q", got)
	}
}
