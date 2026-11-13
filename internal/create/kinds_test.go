package create

import (
	"testing"

	"mapmygo/internal/classify"
	"mapmygo/internal/config"
)

func kind(t *testing.T, layer, name string) int {
	t.Helper()
	i, ok := classify.KindIndex(layer, name)
	if !ok {
		t.Fatalf("no kind %s/%s", layer, name)
	}
	return int(i)
}

func TestKindTablesDefaultsAreTilemakers(t *testing.T) {
	enabled, minZoom := kindTables(config.Default())
	for i, k := range classify.Kinds {
		// A layer's own minimum zoom can raise a class, so the default is the larger.
		want := max(k.MinZoom, config.Default().Layers[k.Layer].MinZoom)
		if !enabled[i] || minZoom[i] != want {
			t.Errorf("%s/%s: enabled=%v zoom=%d, want enabled at %d", k.Layer, k.Name(), enabled[i], minZoom[i], want)
		}
	}
	// The values the user sees in the menu.
	for name, want := range map[string]int{"motorway": 4, "motorway_link": 9, "residential": 12, "service": 13, "footway": 14} {
		if got := minZoom[kind(t, "transportation", name)]; got != want {
			t.Errorf("%s starts at %d, want %d", name, got, want)
		}
	}
}

func TestKindTablesFollowTheClassSettings(t *testing.T) {
	cfg := config.Default()
	l := cfg.Layers["transportation"]
	l.Classes["service"] = config.Zoom{Off: true}
	l.Classes["residential"] = config.Zoom{Zoom: 14}
	l.Classes["footway"] = config.Zoom{Zoom: 10}
	l.Classes["motorway"] = config.Zoom{Zoom: 1} // below the layer's own minimum of 4
	cfg.Layers["transportation"] = l

	enabled, minZoom := kindTables(cfg)
	if enabled[kind(t, "transportation", "service")] {
		t.Error("service is hidden but still enabled")
	}
	if !enabled[kind(t, "transportation", "track")] {
		t.Error("hiding service hid track")
	}
	if got := minZoom[kind(t, "transportation", "residential")]; got != 14 {
		t.Errorf("residential = %d, want 14", got)
	}
	if got := minZoom[kind(t, "transportation", "footway")]; got != 10 {
		t.Errorf("footway = %d, want 10 (a class may be moved earlier than its default)", got)
	}
	if got := minZoom[kind(t, "transportation", "motorway")]; got != 4 {
		t.Errorf("motorway = %d: a class cannot start before its layer (4)", got)
	}
}

func TestKindTablesHideADisabledLayer(t *testing.T) {
	cfg := config.Default()
	w := cfg.Layers["waterway"]
	w.Enabled = false
	cfg.Layers["waterway"] = w
	enabled, _ := kindTables(cfg)
	for i, k := range classify.Kinds {
		if enabled[i] == (k.Layer == "waterway") {
			t.Errorf("%s/%s enabled = %v with waterway disabled", k.Layer, k.Name(), enabled[i])
		}
	}
}

func TestKindOptionsCarryTheAreaRuleAndLayerFloor(t *testing.T) {
	_, _, floor, area := kindOptions(config.Default())
	b, r, tr := kind(t, "building", "building"), kind(t, "landuse", "residential"), kind(t, "transportation", "motorway")
	if area[b] != classify.ByArea || area[r] != classify.ResidentialArea || area[tr] != classify.NoArea {
		t.Errorf("rules: building %v, residential %v, motorway %v", area[b], area[r], area[tr])
	}
	if floor[b] != 13 || floor[tr] != 4 || floor[r] != 4 {
		t.Errorf("floors: building %d, motorway %d, residential %d", floor[b], floor[tr], floor[r])
	}

	cfg := config.Default()
	l := cfg.Layers["building"]
	l.ByArea = false
	cfg.Layers["building"] = l
	_, _, _, area = kindOptions(cfg)
	if area[b] != classify.NoArea {
		t.Error("by_area off still reached the tiler")
	}
	if area[r] != classify.ResidentialArea {
		t.Error("turning off the building rule turned off landuse's")
	}
}
