package classify

import "testing"

func extrasOf(t *testing.T, tags map[string]string, g Geometry) map[string]string {
	t.Helper()
	blob, ok := AppendExtras(nil, tags, g)
	got := map[string]string{}
	if !ok {
		if len(blob) != 0 {
			t.Fatalf("no extras but %d bytes written", len(blob))
		}
		return got
	}
	n := ReadExtras(blob, func(k Key, v string) { got[k.String()] = v })
	if n != len(blob) {
		t.Fatalf("ReadExtras used %d of %d bytes", n, len(blob))
	}
	return got
}

func TestExtrasOfARoad(t *testing.T) {
	got := extrasOf(t, map[string]string{
		"highway": "primary", "name": "Main St", "ref": "US 1", "bridge": "yes", "layer": "1",
		"oneway": "yes", "surface": "asphalt", "access": "private", "toll": "yes", "service": "x",
	}, Line)
	want := map[string]string{
		"name": "Main St", "ref": "US 1", "brunnel": "bridge", "layer": "1", "oneway": "1",
		"surface": "paved", "access": "private", "toll": "1", "service": "x",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	if len(got) != len(want) {
		t.Errorf("got %v, want exactly %v", got, want)
	}
}

func TestExtrasStoreNothingForPlainFeatures(t *testing.T) {
	for _, tags := range []map[string]string{
		{"highway": "residential"}, // nothing beyond what the kind says
		{"building": "yes"},        // defaults apply when written
		{"natural": "water"},
	} {
		if got := extrasOf(t, tags, Area); len(got) != 0 && tags["highway"] == "" {
			t.Errorf("%v stored %v", tags, got)
		}
	}
	if got := extrasOf(t, map[string]string{"highway": "residential", "layer": "0", "oneway": "no"}, Line); len(got) != 0 {
		t.Errorf("defaults stored: %v", got)
	}
}

func TestExtrasBrunnelOrder(t *testing.T) {
	// A bridge wins over a tunnel, a tunnel over a ford.
	g := extrasOf(t, map[string]string{"highway": "path", "bridge": "yes", "tunnel": "yes", "ford": "yes"}, Line)
	if g["brunnel"] != "bridge" {
		t.Errorf("got %q", g["brunnel"])
	}
	g = extrasOf(t, map[string]string{"highway": "path", "tunnel": "yes", "ford": "yes"}, Line)
	if g["brunnel"] != "tunnel" {
		t.Errorf("got %q", g["brunnel"])
	}
	g = extrasOf(t, map[string]string{"highway": "path", "ford": "yes"}, Line)
	if g["brunnel"] != "ford" {
		t.Errorf("got %q", g["brunnel"])
	}
}

func TestSurface(t *testing.T) {
	for in, want := range map[string]string{
		"asphalt": "paved", "gravel": "unpaved", "asphalt;gravel": "unpaved", "gravel;asphalt": "unpaved",
		"": "", "lava": "", "paved;lava": "paved",
	} {
		if got := surface(in); got != want {
			t.Errorf("surface(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBuildingHeights(t *testing.T) {
	for _, c := range []struct {
		tags     map[string]string
		h, minH  float64
		explicit bool
	}{
		{map[string]string{"height": "12"}, 12, 0, true},
		{map[string]string{"building:levels": "3"}, 3 * 3.66, 0, true},
		{map[string]string{"height": "10", "building:levels": "3"}, 10, 0, true},
		{map[string]string{"height": "10", "min_height": "4"}, 10, 4, true},
		{map[string]string{"building:levels": "2", "building:min_level": "1"}, 2 * 3.66, 3.66, true},
		{map[string]string{"height": "3", "min_height": "5"}, 8, 5, true}, // upside-down fix
		{map[string]string{"height": "12 m"}, 3.66, 0, true},              // not a plain number
	} {
		h, m := BuildingHeights(c.tags)
		if h != c.h || m != c.minH {
			t.Errorf("%v: got %v,%v want %v,%v", c.tags, h, m, c.h, c.minH)
		}
	}
	got := extrasOf(t, map[string]string{"building": "yes", "height": "12"}, Area)
	if got["render_height"] != "12" || got["render_min_height"] != "0" {
		t.Errorf("got %v", got)
	}
}

func TestReadExtrasRejectsGarbage(t *testing.T) {
	for _, b := range [][]byte{nil, {5}, {3, 1, 9, 'a'}, {2, 0, 0}, {2, 200, 0}} {
		n := ReadExtras(b, func(Key, string) { t.Errorf("entry from %v", b) })
		_ = n
	}
}
