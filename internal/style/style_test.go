package style

import (
	"image/color"
	"math"
	"testing"
)

func TestDefaultStyleParses(t *testing.T) {
	st, err := Default()
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Skipped) != 0 {
		t.Fatalf("default style skips layers: %v", st.Skipped)
	}
	found := map[string]bool{}
	for _, name := range st.SourceLayers() {
		found[name] = true
	}
	for _, want := range []string{"transportation", "water", "landcover", "boundary"} {
		if !found[want] {
			t.Errorf("default style does not use source-layer %q", want)
		}
	}
}

func TestUnsupportedLayersAreSkipped(t *testing.T) {
	st, err := Parse([]byte(`{"version":8,"layers":[
		{"id":"dots","type":"hillshade","source":"x"},
		{"id":"bg","type":"background","paint":{"background-color":"#fff"}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Skipped) != 1 || len(st.Layers) != 1 {
		t.Fatalf("skipped=%v layers=%d", st.Skipped, len(st.Layers))
	}
}

func TestRejectsWrongVersion(t *testing.T) {
	if _, err := Parse([]byte(`{"version":7,"layers":[]}`)); err == nil {
		t.Fatal("expected error for version 7")
	}
}

func TestDataDrivenPaint(t *testing.T) {
	st, err := Parse([]byte(`{"version":8,"layers":[
		{"id":"f","type":"fill","source-layer":"x","paint":{
			"fill-color":["match",["get","class"],"park","#00ff00",["wood","grass"],"#008800","#cccccc"],
			"fill-opacity":["case",["has","old"],0.5,1]}},
		{"id":"c","type":"circle","source-layer":"x","paint":{
			"circle-radius":["interpolate",["linear"],["get","rank"],1,10,3,2]}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	f, c := st.Layers[0], st.Layers[1]
	if !f.DataDriven() || !c.DataDriven() {
		t.Fatal("layers should be data-driven")
	}
	feature := func(props map[string]any) Feature { return Feature{Properties: props, GeomType: "Polygon", Zoom: 10} }
	for _, tc := range []struct {
		props map[string]any
		want  color.NRGBA
		alpha float64
	}{
		{map[string]any{"class": "park"}, color.NRGBA{G: 255, A: 255}, 1},
		{map[string]any{"class": "grass", "old": true}, color.NRGBA{G: 0x88, A: 255}, 0.5},
		{map[string]any{"class": "sand"}, color.NRGBA{R: 0xcc, G: 0xcc, B: 0xcc, A: 255}, 1},
	} {
		p, err := f.PaintFor(10, feature(tc.props))
		if err != nil {
			t.Fatal(err)
		}
		if p.Color != tc.want || p.Opacity != tc.alpha {
			t.Errorf("%v: got %v/%v, want %v/%v", tc.props, p.Color, p.Opacity, tc.want, tc.alpha)
		}
	}
	p, err := c.PaintFor(10, feature(map[string]any{"rank": int64(2)}))
	if err != nil || p.Radius != 6 {
		t.Errorf("radius = %v, %v; want 6", p.Radius, err)
	}
}

func TestExpressionFilters(t *testing.T) {
	st, err := Parse([]byte(`{"version":8,"layers":[
		{"id":"a","type":"fill","source-layer":"x","filter":["!",["==",["get","class"],"b"]]},
		{"id":"b","type":"fill","source-layer":"x","filter":["match",["get","class"],["a","b"],true,false]}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	feat := func(class string) Feature { return Feature{Properties: map[string]any{"class": class}} }
	notB, ab := st.Layers[0].Filter, st.Layers[1].Filter
	if !notB(feat("a")) || notB(feat("b")) {
		t.Error("! filter wrong")
	}
	if !ab(feat("b")) || ab(feat("c")) {
		t.Error("match filter wrong")
	}
}

func TestLineWidthInterpolatesWithZoom(t *testing.T) {
	st, err := Parse([]byte(`{"version":8,"layers":[
		{"id":"r","type":"line","source-layer":"transportation",
		 "paint":{"line-width":["interpolate",["linear"],["zoom"],10,1,14,5]}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	l := st.Layers[0]
	cases := map[float64]float64{
		0:  1,
		10: 1,
		12: 3,
		14: 5,
		20: 5,
	}
	for zoom, want := range cases {
		p, err := l.PaintAt(zoom)
		if err != nil {
			t.Fatal(err)
		}
		if math.Abs(p.Width-want) > 1e-9 {
			t.Errorf("width at zoom %v = %v, want %v", zoom, p.Width, want)
		}
	}
}

func TestStepExpression(t *testing.T) {
	st, err := Parse([]byte(`{"version":8,"layers":[
		{"id":"b","type":"background","paint":{"background-opacity":["step",["zoom"],0.2,6,0.5,12,1]}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	l := st.Layers[0]
	for zoom, want := range map[float64]float64{0: 0.2, 6: 0.5, 11: 0.5, 12: 1} {
		p, _ := l.PaintAt(zoom)
		if p.Opacity != want {
			t.Errorf("opacity at zoom %v = %v, want %v", zoom, p.Opacity, want)
		}
	}
}

func TestColorParsing(t *testing.T) {
	cases := map[string]color.NRGBA{
		"#fff":               {255, 255, 255, 255},
		"#102030":            {0x10, 0x20, 0x30, 255},
		"#10203080":          {0x10, 0x20, 0x30, 0x80},
		"rgb(1, 2, 3)":       {1, 2, 3, 255},
		"rgba(0, 0, 0, 0.5)": {0, 0, 0, 128},
		"transparent":        {0, 0, 0, 0},
	}
	for in, want := range cases {
		got, err := parseColorString(in)
		if err != nil {
			t.Errorf("%q: %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("%q = %v, want %v", in, got, want)
		}
	}
	if _, err := parseColorString("chartreuse-ish"); err == nil {
		t.Error("expected error for unknown color name")
	}
}

func TestFilters(t *testing.T) {
	feat := func(class string, admin float64) Feature {
		return Feature{
			Properties: map[string]any{"class": class, "admin_level": admin},
			GeomType:   "LineString",
			Zoom:       8,
		}
	}
	cases := []struct {
		name   string
		filter string
		f      Feature
		want   bool
	}{
		{"legacy eq", `["==","class","motorway"]`, feat("motorway", 0), true},
		{"legacy eq miss", `["==","class","motorway"]`, feat("track", 0), false},
		{"legacy in", `["in","class","minor","track"]`, feat("track", 0), true},
		{"legacy !in", `["!in","class","minor","track"]`, feat("track", 0), false},
		{"legacy <=", `["<=","admin_level",4]`, feat("", 2), true},
		{"legacy <= miss", `["<=","admin_level",4]`, feat("", 6), false},
		{"expression get", `["==",["get","class"],"park"]`, feat("park", 0), true},
		{"geometry type", `["==",["geometry-type"],"LineString"]`, feat("", 0), true},
		{"zoom", `[">=",["zoom"],8]`, feat("", 0), true},
		{"has", `["has","class"]`, feat("", 0), true},
		{"!has", `["!has","name"]`, feat("", 0), true},
		{"all", `["all",["==","class","track"],["<=","admin_level",4]]`, feat("track", 9), false},
		{"any", `["any",["==","class","track"],["==","class","path"]]`, feat("path", 0), true},
		{"none", `["none",["==","class","track"]]`, feat("track", 0), false},
	}
	for _, c := range cases {
		st, err := Parse([]byte(`{"version":8,"layers":[
			{"id":"l","type":"line","source-layer":"x","filter":` + c.filter + `,"paint":{}}
		]}`))
		if err != nil {
			t.Errorf("%s: parse: %v", c.name, err)
			continue
		}
		if got := st.Layers[0].Filter(c.f); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestVisibilityAndZoomRange(t *testing.T) {
	st, err := Parse([]byte(`{"version":8,"layers":[
		{"id":"b","type":"fill","source-layer":"x","minzoom":13,"maxzoom":15,"paint":{}},
		{"id":"h","type":"fill","source-layer":"x","layout":{"visibility":"none"},"paint":{}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	b, h := st.Layers[0], st.Layers[1]
	if b.Visible(12) || !b.Visible(13) || !b.Visible(14) || b.Visible(15) {
		t.Error("zoom range is wrong: want minzoom inclusive, maxzoom exclusive")
	}
	if h.Visible(5) {
		t.Error("hidden layer should not be visible")
	}
}

func TestSymbolLayerTextField(t *testing.T) {
	st, err := Parse([]byte(`{"version":8,"layers":[
		{"id":"a","type":"symbol","source-layer":"place","layout":{"text-field":"{name}"}},
		{"id":"b","type":"symbol","source-layer":"place","layout":{"text-field":["coalesce",["get","name"],["get","name:latin"]],"text-transform":"uppercase","symbol-placement":"line"}},
		{"id":"c","type":"symbol","source-layer":"place","layout":{"icon-image":"x"}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Layers) != 2 || len(st.Skipped) != 1 {
		t.Fatalf("layers=%d skipped=%v", len(st.Layers), st.Skipped)
	}
	if got := st.Layers[0].TextField(map[string]any{"name": "Oslo"}); got != "Oslo" {
		t.Errorf("template = %q", got)
	}
	if got := st.Layers[1].TextField(map[string]any{"name:latin": "Bern"}); got != "Bern" {
		t.Errorf("coalesce = %q", got)
	}
	if st.Layers[1].Placement != "line" || st.Layers[1].TextTransform != "uppercase" {
		t.Errorf("layout not read: %+v", st.Layers[1])
	}
}
