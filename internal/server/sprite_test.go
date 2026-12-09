package server

import (
	"bytes"
	"encoding/json"
	"image/png"
	"net/http"
	"testing"
)

func TestSpriteEndpoints(t *testing.T) {
	h := newRouter(t, "", "")

	for name, ctype := range map[string]string{
		"sprite.json":    "application/json",
		"sprite@2x.json": "application/json",
		"sprite.png":     "image/png",
		"sprite@2x.png":  "image/png",
	} {
		w := do(h, http.MethodGet, "/sprites/"+name, nil)
		if w.Code != http.StatusOK {
			t.Errorf("%s: status %d", name, w.Code)
			continue
		}
		if got := w.Header().Get("Content-Type"); got != ctype {
			t.Errorf("%s: content-type %q, want %q", name, got, ctype)
		}
		if ctype == "image/png" {
			if _, err := png.Decode(bytes.NewReader(w.Body.Bytes())); err != nil {
				t.Errorf("%s: not a valid PNG: %v", name, err)
			}
		}
	}

	for _, name := range []string{"sprite.svg", "..%2Fsprite.json", "other.json", "README.md", "sprite@3x.png"} {
		if w := do(h, http.MethodGet, "/sprites/"+name, nil); w.Code != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", name, w.Code)
		}
	}
}

func TestSpriteSheetsAreConsistent(t *testing.T) {
	h := newRouter(t, "", "")
	type entry struct{ Width, Height, X, Y, PixelRatio int }

	for _, suffix := range []string{"", "@2x"} {
		var idx map[string]entry
		if err := json.Unmarshal(do(h, http.MethodGet, "/sprites/sprite"+suffix+".json", nil).Body.Bytes(), &idx); err != nil {
			t.Fatal(err)
		}
		img, err := png.Decode(bytes.NewReader(do(h, http.MethodGet, "/sprites/sprite"+suffix+".png", nil).Body.Bytes()))
		if err != nil {
			t.Fatal(err)
		}
		b := img.Bounds()
		for id, e := range idx {
			if e.X < 0 || e.Y < 0 || e.X+e.Width > b.Dx() || e.Y+e.Height > b.Dy() {
				t.Errorf("sprite%s %q lies outside the %dx%d sheet", suffix, id, b.Dx(), b.Dy())
			}
		}
		if _, ok := idx["marker"]; !ok {
			t.Errorf("sprite%s has no fallback \"marker\" icon", suffix)
		}
	}
}

func TestStyleReferencesSprite(t *testing.T) {
	h := newRouter(t, "", "")
	var st struct {
		Sprite string `json:"sprite"`
	}
	if err := json.Unmarshal(do(h, http.MethodGet, "/style.json", nil).Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Sprite != "http://example.com/sprites/sprite" {
		t.Errorf("sprite = %q", st.Sprite)
	}
}

// Every icon the default style can name must exist in the sheet: the fallback
// "marker", and the POI classes the poi-dot layers colour.
func TestDefaultStyleIconsExist(t *testing.T) {
	h := newRouter(t, "", "")
	var idx map[string]json.RawMessage
	if err := json.Unmarshal(do(h, http.MethodGet, "/sprites/sprite.json", nil).Body.Bytes(), &idx); err != nil {
		t.Fatal(err)
	}
	var st struct {
		Layers []struct {
			ID     string         `json:"id"`
			Layout map[string]any `json:"layout"`
			Filter []any          `json:"filter"`
		} `json:"layers"`
	}
	if err := json.Unmarshal(do(h, http.MethodGet, "/style.json", nil).Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	icons := 0
	for _, l := range st.Layers {
		if l.Layout["icon-image"] != nil {
			icons++
		}
		// poi-dot-* filters end with ["in", "class", ...]: each class should have an icon.
		if len(l.Filter) == 3 && l.Filter[0] == "all" {
			in, _ := l.Filter[2].([]any)
			if len(in) > 2 && in[0] == "in" && in[1] == "class" {
				for _, c := range in[2:] {
					if _, ok := idx[c.(string)]; !ok {
						t.Errorf("layer %s: class %q has no sprite", l.ID, c)
					}
				}
			}
		}
	}
	if icons == 0 {
		t.Error("default style uses no icon-image")
	}
}
