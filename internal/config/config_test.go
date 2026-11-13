package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"mapmygo/internal/classify"
)

func write(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDefaultsAreTilemakersTable(t *testing.T) {
	cfg := Default()
	for _, k := range classify.Kinds {
		l, ok := cfg.Layers[k.Layer]
		if !ok {
			t.Fatalf("no layer %s", k.Layer)
		}
		z, ok := l.Classes[k.Name()]
		if !ok || z.Off || z.Zoom != k.MinZoom {
			t.Errorf("%s/%s = %v, want zoom %d", k.Layer, k.Name(), z, k.MinZoom)
		}
		if !l.Enabled {
			t.Errorf("layer %s is not enabled by default", k.Layer)
		}
	}
	// A few of tilemaker's road zooms, which the user sees in the menu.
	for _, tc := range []struct {
		name string
		want int
	}{{"motorway", 4}, {"motorway_link", 9}, {"primary", 7}, {"secondary", 9}, {"tertiary", 11}, {"residential", 12}, {"service", 13}, {"footway", 14}, {"rail_main", 8}} {
		if got := cfg.Layers["transportation"].Classes[tc.name]; got.Zoom != tc.want {
			t.Errorf("transportation %s = %v, want %d", tc.name, got, tc.want)
		}
	}
	if err := cfg.Validate(); err != nil {
		t.Errorf("the defaults are invalid: %v", err)
	}
}

func TestLoadMergesOverDefaults(t *testing.T) {
	cfg, err := Load(write(t, `
max_zoom: 12
layers:
  transportation:
    classes:
      residential: 14
      motorway_link: 6
`))
	if err != nil {
		t.Fatal(err)
	}
	def := Default()
	if cfg.MaxZoom != 12 || cfg.Name != def.Name {
		t.Errorf("top-level settings: max_zoom %d, name %q", cfg.MaxZoom, cfg.Name)
	}
	tr := cfg.Layers["transportation"]
	if tr.Classes["residential"].Zoom != 14 || tr.Classes["motorway_link"].Zoom != 6 {
		t.Errorf("overrides were not applied: %v", tr.Classes)
	}
	// Everything the file did not mention keeps its default.
	if !tr.Enabled || tr.MinZoom != def.Layers["transportation"].MinZoom {
		t.Errorf("transportation enabled=%v min_zoom=%d: a file that only sets classes must not change these", tr.Enabled, tr.MinZoom)
	}
	if tr.Classes["service"] != def.Layers["transportation"].Classes["service"] {
		t.Errorf("service = %v, want its default", tr.Classes["service"])
	}
	if !reflect.DeepEqual(cfg.Layers["building"], def.Layers["building"]) {
		t.Errorf("a layer the file does not mention changed: %+v", cfg.Layers["building"])
	}
}

// Setting one value of a layer used to switch the layer off, because YAML
// replaced the whole entry and enabled came back false.
func TestSettingMinZoomDoesNotDisableTheLayer(t *testing.T) {
	cfg, err := Load(write(t, "layers:\n  waterway:\n    min_zoom: 10\n"))
	if err != nil {
		t.Fatal(err)
	}
	w := cfg.Layers["waterway"]
	if !w.Enabled || w.MinZoom != 10 || len(w.Classes) == 0 {
		t.Errorf("waterway = %+v", w)
	}
	cfg, err = Load(write(t, "layers:\n  waterway:\n    enabled: false\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Layers["waterway"].Enabled || cfg.Layers["waterway"].MinZoom != Default().Layers["waterway"].MinZoom {
		t.Errorf("waterway = %+v", cfg.Layers["waterway"])
	}
}

func TestClassesCanBeOff(t *testing.T) {
	for _, word := range []string{"off", "false", "no", "hidden"} {
		cfg, err := Load(write(t, "layers:\n  transportation:\n    classes:\n      service: "+word+"\n"))
		if err != nil {
			t.Fatalf("%s: %v", word, err)
		}
		k, _ := classify.KindIndex("transportation", "service")
		if _, shown := cfg.ClassZoom(classify.Kinds[k]); shown {
			t.Errorf("service: %s should hide it", word)
		}
		if _, shown := cfg.ClassZoom(classify.Kinds[mustKind(t, "transportation", "track")]); !shown {
			t.Errorf("turning service %s hid track too", word)
		}
	}
}

func mustKind(t *testing.T, layer, name string) uint8 {
	t.Helper()
	i, ok := classify.KindIndex(layer, name)
	if !ok {
		t.Fatalf("no kind %s/%s", layer, name)
	}
	return i
}

func TestLoadErrorsPointAtTheLine(t *testing.T) {
	for _, tc := range []struct {
		name, yaml string
		want       []string
	}{
		{"unknown layer", "layers:\n  roads:\n    enabled: true\n", []string{"line 2", `unknown layer "roads"`, "transportation"}},
		{"unknown class", "layers:\n  transportation:\n    classes:\n      motorwaylink: 9\n", []string{"line 4", `no class "motorwaylink"`, "motorway_link"}},
		{"not a zoom", "layers:\n  transportation:\n    classes:\n      service: soon\n", []string{"line 4", `"soon"`}},
		{"zoom too big", "layers:\n  transportation:\n    classes:\n      service: 40\n", []string{"line 4", `"40"`}},
		{"not a scalar", "layers:\n  transportation:\n    classes:\n      service: [1, 2]\n", []string{"line 4", "a number or the word off"}},
	} {
		_, err := Load(write(t, tc.yaml))
		if err == nil {
			t.Errorf("%s: no error", tc.name)
			continue
		}
		for _, w := range tc.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: error %q does not contain %q", tc.name, err, w)
			}
		}
	}
}

func TestSaveThenLoadRoundTrips(t *testing.T) {
	cfg := Default()
	l := cfg.Layers["transportation"]
	l.Classes["service"] = Zoom{Off: true}
	l.Classes["residential"] = Zoom{Zoom: 10}
	cfg.Layers["transportation"] = l

	p := filepath.Join(t.TempDir(), "saved.yaml")
	if err := Save(p, cfg); err != nil {
		t.Fatal(err)
	}
	text, _ := os.ReadFile(p)
	for _, want := range []string{"motorway_link: 9", "service: off", "residential: 10"} {
		if !strings.Contains(string(text), want) {
			t.Errorf("the saved file does not contain %q", want)
		}
	}
	back, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back.Layers, cfg.Layers) {
		t.Error("the layers changed in a save and load")
	}
}

func TestLoadDoesNotLeakBetweenCalls(t *testing.T) {
	if _, err := Load(write(t, "layers:\n  transportation:\n    classes:\n      residential: 3\n")); err != nil {
		t.Fatal(err)
	}
	if z := Default().Layers["transportation"].Classes["residential"]; z.Zoom != 12 {
		t.Errorf("a loaded file changed the defaults: residential = %v", z)
	}
	cfg, err := Load(write(t, "max_zoom: 9\n"))
	if err != nil {
		t.Fatal(err)
	}
	if z := cfg.Layers["transportation"].Classes["residential"]; z.Zoom != 12 {
		t.Errorf("a second load saw the first's settings: residential = %v", z)
	}
}

func TestClassZoomRules(t *testing.T) {
	cfg := Default()
	ki := func(layer, name string) classify.Kind { return classify.Kinds[mustKind(t, layer, name)] }

	if z, shown := cfg.ClassZoom(ki("transportation", "motorway_link")); !shown || z != 9 {
		t.Errorf("motorway_link = %d, %v", z, shown)
	}
	// The layer's minimum zoom raises a class that would start earlier, never lowers one.
	l := cfg.Layers["transportation"]
	l.MinZoom = 10
	cfg.Layers["transportation"] = l
	if z, _ := cfg.ClassZoom(ki("transportation", "motorway")); z != 10 {
		t.Errorf("motorway under a layer minimum of 10 = %d, want 10", z)
	}
	if z, _ := cfg.ClassZoom(ki("transportation", "footway")); z != 14 {
		t.Errorf("footway under a layer minimum of 10 = %d, want 14", z)
	}
	// A disabled layer hides all its classes.
	l.Enabled = false
	cfg.Layers["transportation"] = l
	if _, shown := cfg.ClassZoom(ki("transportation", "motorway")); shown {
		t.Error("a disabled layer showed a class")
	}
	// A configuration with no entry for a layer falls back to the table.
	if z, shown := (Config{}).ClassZoom(ki("transportation", "tertiary")); !shown || z != 11 {
		t.Errorf("with no layers configured: tertiary = %d, %v", z, shown)
	}
}

func TestValidateRejectsBadClassZooms(t *testing.T) {
	cfg := Default()
	l := cfg.Layers["transportation"]
	l.Classes["service"] = Zoom{Zoom: 99}
	l.MinZoom = -1
	cfg.Layers["transportation"] = l
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "service") || !strings.Contains(err.Error(), "min_zoom") {
		t.Errorf("Validate = %v", err)
	}
}

func TestByAreaDefaultsAndScope(t *testing.T) {
	cfg := Default()
	for _, layer := range []string{"building", "water", "landcover", "landuse"} {
		if !cfg.Layers[layer].ByArea || !HasAreaRule(layer) {
			t.Errorf("layer %s: by_area %v, has rule %v: both should be true", layer, cfg.Layers[layer].ByArea, HasAreaRule(layer))
		}
	}
	for _, layer := range []string{"transportation", "waterway", "place", "poi", "park", "boundary"} {
		if cfg.Layers[layer].ByArea || HasAreaRule(layer) {
			t.Errorf("layer %s should not have the area rule", layer)
		}
	}
}

func TestByAreaCanBeSetAndIsValidated(t *testing.T) {
	cfg, err := Load(write(t, "layers:\n  building:\n    by_area: false\n"))
	if err != nil {
		t.Fatal(err)
	}
	b := cfg.Layers["building"]
	if b.ByArea || !b.Enabled || b.MinZoom != Default().Layers["building"].MinZoom {
		t.Errorf("building = %+v: turning by_area off must not touch the rest", b)
	}
	if !cfg.Layers["water"].ByArea {
		t.Error("another layer lost its area rule")
	}
	// It means nothing for a layer without the rule, and the error says which have it.
	_, err = Load(write(t, "layers:\n  transportation:\n    by_area: true\n"))
	if err == nil {
		t.Fatal("by_area on transportation was accepted")
	}
	for _, want := range []string{"line 2", "transportation", "building"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

func TestByAreaIsSavedOnlyWhereItApplies(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.yaml")
	if err := Save(p, Default()); err != nil {
		t.Fatal(err)
	}
	text, _ := os.ReadFile(p)
	if n := strings.Count(string(text), "by_area: true"); n != 4 {
		t.Errorf("by_area: true appears %d times, want 4 (building, landcover, landuse, water)", n)
	}
	back, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back.Layers, Default().Layers) {
		t.Error("the defaults changed in a save and load")
	}
	// Off survives a round trip too.
	cfg := Default()
	l := cfg.Layers["water"]
	l.ByArea = false
	cfg.Layers["water"] = l
	Save(p, cfg)
	back, _ = Load(p)
	if back.Layers["water"].ByArea {
		t.Error("by_area: false was lost in a save and load")
	}
}

func TestAreaRuleAndFloor(t *testing.T) {
	cfg := Default()
	bk := classify.Kinds[mustKind(t, "building", "building")]
	rk := classify.Kinds[mustKind(t, "landuse", "residential")]
	if cfg.AreaRule(bk) != classify.ByArea || cfg.AreaRule(rk) != classify.ResidentialArea {
		t.Errorf("rules: building %v, residential %v", cfg.AreaRule(bk), cfg.AreaRule(rk))
	}
	l := cfg.Layers["building"]
	l.ByArea = false
	cfg.Layers["building"] = l
	if cfg.AreaRule(bk) != classify.NoArea {
		t.Error("by_area off still gave the building rule")
	}
	if cfg.AreaRule(rk) != classify.ResidentialArea {
		t.Error("turning off the building rule changed landuse")
	}
	if got := cfg.LayerFloor(bk); got != 13 {
		t.Errorf("building floor = %d, want 13", got)
	}
	// Unconfigured: the kind's own rule, no floor.
	if (Config{}).AreaRule(bk) != classify.ByArea || (Config{}).LayerFloor(bk) != 0 {
		t.Error("an empty configuration should fall back to the table")
	}
}
