package cli

import (
	"fmt"
	"strings"
	"testing"

	"mapmygo/internal/classify"
	"mapmygo/internal/config"
)

func TestLayerAndClassOrderFollowsTheTable(t *testing.T) {
	cfg := config.Default()
	names := layerNames(&cfg)
	if names[0] != "transportation" {
		t.Errorf("first layer = %s, want transportation", names[0])
	}
	if len(names) != len(cfg.Layers) {
		t.Errorf("%d layers listed, %d configured", len(names), len(cfg.Layers))
	}
	// Roads run from the biggest to the smallest, as tilemaker lists them, not alphabetically.
	roads := layerClasses("transportation")
	want := []string{"motorway", "motorway_link", "trunk", "trunk_link", "primary", "primary_link"}
	for i, w := range want {
		if roads[i] != w {
			t.Fatalf("road classes start %v, want %v", roads[:len(want)], want)
		}
	}
	// Every kind of every layer is listed once.
	total := 0
	for _, n := range names {
		total += len(layerClasses(n))
	}
	if total != len(classify.Kinds) {
		t.Errorf("%d classes listed, %d kinds", total, len(classify.Kinds))
	}
}

func TestClassTextShowsDefaults(t *testing.T) {
	cfg := config.Default()
	if got := classText(&cfg, "transportation", "motorway_link"); got != "z9" {
		t.Errorf("default row = %q, want z9", got)
	}
	setClass := func(class string, z config.Zoom) {
		l := cfg.Layers["transportation"]
		l.Classes[class] = z
		cfg.Layers["transportation"] = l
	}
	setClass("residential", config.Zoom{Zoom: 14})
	if got := classText(&cfg, "transportation", "residential"); got != "z14   (default z12)" {
		t.Errorf("changed row = %q", got)
	}
	setClass("service", config.Zoom{Off: true})
	if got := classText(&cfg, "transportation", "service"); got != "hidden   (default z13)" {
		t.Errorf("hidden row = %q", got)
	}
	// A class the configuration has no entry for shows the default.
	cfg.Layers["transportation"] = config.Layer{Enabled: true, MinZoom: 4}
	if got := classText(&cfg, "transportation", "track"); got != "z13" {
		t.Errorf("missing entry row = %q, want the default z13", got)
	}
}

func TestChangeCountsAndSummary(t *testing.T) {
	cfg := config.Default()
	if got := layersSummary(&cfg); !strings.HasSuffix(got, "tilemaker's defaults") {
		t.Errorf("summary of defaults = %q", got)
	}
	if strings.Contains(layerRow(&cfg, "transportation"), "changed") {
		t.Errorf("an untouched layer's row says changed: %q", layerRow(&cfg, "transportation"))
	}

	l := cfg.Layers["transportation"]
	l.Classes["residential"] = config.Zoom{Zoom: 10}
	l.Classes["service"] = config.Zoom{Off: true}
	cfg.Layers["transportation"] = l
	if n := changedClasses(&cfg, "transportation"); n != 2 {
		t.Errorf("changed classes = %d, want 2", n)
	}
	if row := layerRow(&cfg, "transportation"); !strings.Contains(row, "2 changed") {
		t.Errorf("row = %q", row)
	}

	w := cfg.Layers["waterway"]
	w.Enabled = false
	cfg.Layers["waterway"] = w
	if !layerChanged(&cfg, "waterway") || layerChanged(&cfg, "building") {
		t.Error("layerChanged is wrong")
	}
	if row := layerRow(&cfg, "waterway"); !strings.Contains(row, "hidden") || !strings.Contains(row, "changed") {
		t.Errorf("disabled layer row = %q", row)
	}
	if got := layersSummary(&cfg); !strings.Contains(got, "3 changed") || !strings.HasPrefix(got, fmt.Sprintf("%d of %d", len(cfg.Layers)-1, len(cfg.Layers))) {
		t.Errorf("summary = %q, want all but one of %d layers shown, 3 changed", got, len(cfg.Layers))
	}
}

func TestResetRestoresDefaultsWithoutAliasing(t *testing.T) {
	cfg := config.Default()
	l := cfg.Layers["transportation"]
	l.Enabled, l.MinZoom = false, 9
	l.Classes["residential"] = config.Zoom{Off: true}
	cfg.Layers["transportation"] = l
	w := cfg.Layers["waterway"]
	w.MinZoom = 12
	cfg.Layers["waterway"] = w

	resetLayer(&cfg, "transportation")
	if changedClasses(&cfg, "transportation") != 0 || layerChanged(&cfg, "transportation") {
		t.Error("resetLayer left changes in the layer")
	}
	if !layerChanged(&cfg, "waterway") {
		t.Error("resetLayer touched another layer")
	}
	// Changing the reset layer must not change what the next reset restores.
	l = cfg.Layers["transportation"]
	l.Classes["service"] = config.Zoom{Zoom: 3}
	cfg.Layers["transportation"] = l
	resetAllLayers(&cfg)
	if got := layersSummary(&cfg); !strings.HasSuffix(got, "tilemaker's defaults") {
		t.Errorf("after resetting everything: %q", got)
	}
	if z := config.Default().Layers["transportation"].Classes["service"]; z.Zoom != 13 {
		t.Errorf("a reset aliased the defaults: service = %v", z)
	}
}

func TestZoomChoices(t *testing.T) {
	def := config.Zoom{Zoom: 12}
	ch := zoomChoices(def, def, 14)
	if len(ch) != 14+2 || !ch[0].zoom.Off {
		t.Fatalf("%d choices; the first should be hidden", len(ch))
	}
	marked := 0
	for _, c := range ch {
		if strings.Contains(c.label, "tilemaker default") {
			marked++
			if c.zoom != def {
				t.Errorf("the default mark is on %v", c.zoom)
			}
		}
	}
	if marked != 1 {
		t.Errorf("%d choices marked as the default", marked)
	}
	// A hidden default is marked too, and a current value beyond the list is kept.
	ch = zoomChoices(config.Zoom{Zoom: 20}, config.Zoom{Off: true}, 14)
	if !strings.Contains(ch[0].label, "tilemaker default") {
		t.Errorf("hidden default not marked: %q", ch[0].label)
	}
	last := ch[len(ch)-1]
	if last.zoom.Zoom != 20 {
		t.Errorf("the current value 20 is not offered: last = %v", last)
	}
}

func TestByAreaCountsAsAChange(t *testing.T) {
	cfg := config.Default()
	if layerChanged(&cfg, "building") {
		t.Fatal("the defaults count as changed")
	}
	l := cfg.Layers["building"]
	l.ByArea = false
	cfg.Layers["building"] = l
	if !layerChanged(&cfg, "building") {
		t.Error("turning the area rule off is not a change")
	}
	if got := layersSummary(&cfg); !strings.Contains(got, "1 changed") {
		t.Errorf("summary = %q", got)
	}
	resetLayer(&cfg, "building")
	if layerChanged(&cfg, "building") || !cfg.Layers["building"].ByArea {
		t.Error("resetting the layer did not restore the area rule")
	}
	if !strings.Contains(areaText(true), "yes") || !strings.Contains(areaText(false), "no") {
		t.Error("areaText does not say yes and no")
	}
}
