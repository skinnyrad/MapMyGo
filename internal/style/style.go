package style

import (
	"encoding/json"
	"fmt"
	"image/color"
	"os"

	_ "embed"
)

//go:embed default.json
var defaultStyle []byte

// Style is the subset of a Mapbox GL / MapLibre style (version 8) that the
// renderer understands. Unsupported layer types are recorded in Skipped.
type Style struct {
	Name    string
	Layers  []*Layer
	Skipped []string
}

type Layer struct {
	ID          string
	Type        string
	SourceLayer string
	MinZoom     float64
	MaxZoom     float64
	LineCap     string
	LineJoin    string
	Filter      func(Feature) bool

	visible bool
	paint   map[string]json.RawMessage
}

// Feature is the data a filter is evaluated against.
type Feature struct {
	Properties map[string]any
	GeomType   string
	Zoom       float64
}

// Paint holds the resolved paint properties of a layer at a given zoom.
type Paint struct {
	Color   color.NRGBA
	Opacity float64
	Width   float64
}

type rawStyle struct {
	Version *int       `json:"version"`
	Name    string     `json:"name"`
	Layers  []rawLayer `json:"layers"`
}

type rawLayer struct {
	ID          string                     `json:"id"`
	Type        string                     `json:"type"`
	SourceLayer string                     `json:"source-layer"`
	MinZoom     *float64                   `json:"minzoom"`
	MaxZoom     *float64                   `json:"maxzoom"`
	Filter      json.RawMessage            `json:"filter"`
	Layout      map[string]json.RawMessage `json:"layout"`
	Paint       map[string]json.RawMessage `json:"paint"`
}

var supportedTypes = map[string]bool{
	"background": true,
	"fill":       true,
	"line":       true,
}

// Default returns the style embedded in the binary.
func Default() (*Style, error) {
	return Parse(defaultStyle)
}

func Load(path string) (*Style, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	s, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

func Parse(data []byte) (*Style, error) {
	var rs rawStyle
	if err := json.Unmarshal(data, &rs); err != nil {
		return nil, fmt.Errorf("style json: %w", err)
	}
	if rs.Version != nil && *rs.Version != 8 {
		return nil, fmt.Errorf("unsupported style version %d (expected 8)", *rs.Version)
	}

	s := &Style{Name: rs.Name}
	for _, rl := range rs.Layers {
		if rl.ID == "" {
			return nil, fmt.Errorf("layer without an id")
		}
		if !supportedTypes[rl.Type] {
			s.Skipped = append(s.Skipped, fmt.Sprintf("%s (%s)", rl.ID, rl.Type))
			continue
		}
		l, err := compileLayer(rl)
		if err != nil {
			return nil, fmt.Errorf("layer %q: %w", rl.ID, err)
		}
		s.Layers = append(s.Layers, l)
	}
	return s, nil
}

// SourceLayers returns the distinct source-layer names the style draws from.
func (s *Style) SourceLayers() []string {
	seen := map[string]bool{}
	var names []string
	for _, l := range s.Layers {
		if l.SourceLayer != "" && !seen[l.SourceLayer] {
			seen[l.SourceLayer] = true
			names = append(names, l.SourceLayer)
		}
	}
	return names
}

func compileLayer(rl rawLayer) (*Layer, error) {
	l := &Layer{
		ID:          rl.ID,
		Type:        rl.Type,
		SourceLayer: rl.SourceLayer,
		MinZoom:     0,
		MaxZoom:     24,
		LineCap:     "butt",
		LineJoin:    "miter",
		visible:     true,
		paint:       rl.Paint,
	}
	if rl.MinZoom != nil {
		l.MinZoom = *rl.MinZoom
	}
	if rl.MaxZoom != nil {
		l.MaxZoom = *rl.MaxZoom
	}
	if rl.Type != "background" && rl.SourceLayer == "" {
		return nil, fmt.Errorf("missing source-layer")
	}

	if raw, ok := rl.Layout["visibility"]; ok {
		var v string
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, fmt.Errorf("visibility: %w", err)
		}
		l.visible = v != "none"
	}
	if raw, ok := rl.Layout["line-cap"]; ok {
		if err := json.Unmarshal(raw, &l.LineCap); err != nil {
			return nil, fmt.Errorf("line-cap: %w", err)
		}
		if l.LineCap != "butt" && l.LineCap != "round" && l.LineCap != "square" {
			return nil, fmt.Errorf("line-cap %q: want butt, round, or square", l.LineCap)
		}
	}
	if raw, ok := rl.Layout["line-join"]; ok {
		if err := json.Unmarshal(raw, &l.LineJoin); err != nil {
			return nil, fmt.Errorf("line-join: %w", err)
		}
		if l.LineJoin != "bevel" && l.LineJoin != "round" && l.LineJoin != "miter" {
			return nil, fmt.Errorf("line-join %q: want bevel, round, or miter", l.LineJoin)
		}
	}

	filter, err := compileFilter(rl.Filter)
	if err != nil {
		return nil, fmt.Errorf("filter: %w", err)
	}
	l.Filter = filter

	for _, z := range []float64{0, 24} {
		if _, err := l.PaintAt(z); err != nil {
			return nil, err
		}
	}
	return l, nil
}

// Visible reports whether the layer should be drawn at the given zoom.
func (l *Layer) Visible(zoom float64) bool {
	return l.visible && zoom >= l.MinZoom && zoom < l.MaxZoom
}

// PaintAt resolves the layer's paint properties at a zoom level.
func (l *Layer) PaintAt(zoom float64) (Paint, error) {
	p := Paint{Color: color.NRGBA{A: 255}, Opacity: 1, Width: 1}

	var colorProp, opacityProp string
	switch l.Type {
	case "background":
		colorProp, opacityProp = "background-color", "background-opacity"
	case "fill":
		colorProp, opacityProp = "fill-color", "fill-opacity"
	case "line":
		colorProp, opacityProp = "line-color", "line-opacity"
	}

	if raw, ok := l.paint[colorProp]; ok {
		c, err := evalColor(raw, zoom)
		if err != nil {
			return p, fmt.Errorf("%s: %w", colorProp, err)
		}
		p.Color = c
	}
	if raw, ok := l.paint[opacityProp]; ok {
		o, err := evalNumber(raw, zoom)
		if err != nil {
			return p, fmt.Errorf("%s: %w", opacityProp, err)
		}
		p.Opacity = clamp(o, 0, 1)
	}
	if raw, ok := l.paint["line-width"]; ok && l.Type == "line" {
		w, err := evalNumber(raw, zoom)
		if err != nil {
			return p, fmt.Errorf("line-width: %w", err)
		}
		p.Width = w
	}
	return p, nil
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
