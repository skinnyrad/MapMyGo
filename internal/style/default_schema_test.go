package style

import (
	"encoding/json"
	"testing"

	"mapmygo/internal/classify"
)

// The default style is written by hand against the schema the converter writes.
// These tests keep the two together: the classes a style layer asks for must be
// ones the converter can write (a stale one, such as the landcover class "scrub"
// that tilemaker folds into "grass", silently draws nothing), and every class that
// has an area or a line to draw must be drawn by some layer.

// classesIn collects the class values a filter selects, and reports whether it
// selects by class at all.
func classesIn(f any) (classes []string, byClass bool) {
	a, ok := f.([]any)
	if !ok || len(a) == 0 {
		return nil, false
	}
	op, _ := a[0].(string)
	switch op {
	case "==":
		if len(a) == 3 && a[1] == "class" {
			if v, ok := a[2].(string); ok {
				return []string{v}, true
			}
		}
	case "in":
		if len(a) >= 3 && a[1] == "class" {
			for _, v := range a[2:] {
				if s, ok := v.(string); ok {
					classes = append(classes, s)
				}
			}
			return classes, true
		}
	case "all", "any":
		for _, sub := range a[1:] {
			c, by := classesIn(sub)
			if by {
				classes, byClass = append(classes, c...), true
			}
		}
		return classes, byClass
	}
	return nil, false
}

type styleLayer struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	SourceLayer string `json:"source-layer"`
	Filter      any    `json:"filter"`
}

func defaultLayers(t *testing.T) []styleLayer {
	t.Helper()
	var doc struct {
		Layers []styleLayer `json:"layers"`
	}
	if err := json.Unmarshal(defaultStyle, &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Layers
}

// schemaClasses returns the classes the converter writes in each layer.
func schemaClasses() map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for _, k := range classify.Kinds {
		if out[k.Layer] == nil {
			out[k.Layer] = map[string]bool{}
		}
		out[k.Layer][k.Class] = true
	}
	return out
}

func TestDefaultStyleOnlyNamesClassesTheConverterWrites(t *testing.T) {
	schema := schemaClasses()
	for _, l := range defaultLayers(t) {
		if l.SourceLayer == "" {
			continue
		}
		classes, by := classesIn(l.Filter)
		if !by {
			continue
		}
		if schema[l.SourceLayer] == nil {
			t.Errorf("layer %s: source-layer %q is not written by the converter", l.ID, l.SourceLayer)
			continue
		}
		for _, c := range classes {
			if !schema[l.SourceLayer][c] {
				t.Errorf("layer %s asks for class %q, which the converter never writes in %s", l.ID, c, l.SourceLayer)
			}
		}
	}
}

// Layers that are labels or points, which a fill-and-line style cannot draw, and
// classes that are boundaries of an area rather than something to see.
var notDrawn = map[string]map[string]bool{
	"place": nil, "poi": nil, "transportation_name": nil, "water_name": nil, "housenumber": nil, "mountain_peak": nil, "aerodrome_label": nil, // symbols
	"landuse": {"suburb": true, "quarter": true, "neighbourhood": true, "dam": true}, // names of areas, not areas to colour
}

func TestEveryDrawableClassIsDrawn(t *testing.T) {
	drawn := map[string]map[string]bool{}
	all := map[string]bool{} // layers drawn whole, by a layer with no class filter
	for _, l := range defaultLayers(t) {
		if l.SourceLayer == "" {
			continue
		}
		classes, by := classesIn(l.Filter)
		if !by {
			all[l.SourceLayer] = true
			continue
		}
		if drawn[l.SourceLayer] == nil {
			drawn[l.SourceLayer] = map[string]bool{}
		}
		for _, c := range classes {
			drawn[l.SourceLayer][c] = true
		}
	}
	for layer, classes := range schemaClasses() {
		if skip, listed := notDrawn[layer]; listed && skip == nil {
			continue
		}
		if all[layer] {
			continue
		}
		for c := range classes {
			if notDrawn[layer][c] || drawn[layer][c] {
				continue
			}
			t.Errorf("the default style never draws %s/%s", layer, c)
		}
	}
}
