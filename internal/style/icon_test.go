package style

import "testing"

func TestIconLayers(t *testing.T) {
	st, err := Parse([]byte(`{"version":8,"layers":[
		{"id":"icon-only","type":"symbol","source-layer":"poi","layout":{"icon-image":["get","class"],"icon-size":["interpolate",["linear"],["zoom"],10,0.5,20,1.5]}},
		{"id":"both","type":"symbol","source-layer":"poi","layout":{"icon-image":"{class}","text-field":"{name}","text-optional":true}},
		{"id":"neither","type":"symbol","source-layer":"poi","layout":{"text-size":10}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Layers) != 2 || len(st.Skipped) != 1 {
		t.Fatalf("layers=%d skipped=%v", len(st.Layers), st.Skipped)
	}
	only, both := st.Layers[0], st.Layers[1]
	if only.TextField != nil || only.IconImage == nil {
		t.Errorf("icon-only layer: text=%v icon=%v", only.TextField != nil, only.IconImage != nil)
	}
	if !both.TextOptional || both.TextField == nil || both.IconImage == nil {
		t.Errorf("combined layer not read: %+v", both)
	}
	if got, err := only.IconSizeAt(15); err != nil || got != 1 {
		t.Errorf("icon-size at 15 = %v, %v; want 1", got, err)
	}
	if got, _ := both.IconSizeAt(15); got != 1 {
		t.Errorf("default icon-size = %v, want 1", got)
	}
}

func TestIconImageExpressions(t *testing.T) {
	has := func(n string) bool { return n == "cafe" || n == "marker" }
	cases := []struct {
		name  string
		expr  string
		props map[string]any
		want  string
	}{
		{"plain name", `"cafe"`, nil, "cafe"},
		{"unknown plain name", `"nope"`, nil, ""},
		{"template", `"{class}"`, map[string]any{"class": "cafe"}, "cafe"},
		{"get", `["get","class"]`, map[string]any{"class": "cafe"}, "cafe"},
		{"image known", `["image",["get","class"]]`, map[string]any{"class": "cafe"}, "cafe"},
		{"image unknown", `["image",["get","class"]]`, map[string]any{"class": "bench"}, ""},
		{"coalesce falls back", `["coalesce",["image",["get","class"]],["image","marker"]]`, map[string]any{"class": "bench"}, "marker"},
		{"coalesce prefers first", `["coalesce",["image",["get","class"]],["image","marker"]]`, map[string]any{"class": "cafe"}, "cafe"},
		{"missing property", `["coalesce",["image",["get","class"]],["image","marker"]]`, map[string]any{}, "marker"},
	}
	for _, c := range cases {
		st, err := Parse([]byte(`{"version":8,"layers":[{"id":"x","type":"symbol","source-layer":"poi","layout":{"icon-image":` + c.expr + `}}]}`))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := st.Layers[0].IconImage(c.props, has); got != c.want {
			t.Errorf("%s: icon = %q, want %q", c.name, got, c.want)
		}
	}

	if _, err := Parse([]byte(`{"version":8,"layers":[{"id":"x","type":"symbol","source-layer":"poi","layout":{"icon-image":["match",1]}}]}`)); err == nil {
		t.Error("an unsupported icon-image expression should be an error")
	}
}
