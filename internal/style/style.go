package style

import (
	"encoding/json"
	"fmt"
	"image/color"
	"os"
	"strings"

	_ "embed"
)

//go:embed default.json
var defaultStyle []byte

// Style is the subset of a Mapbox GL / MapLibre style (version 8) that the
// renderer understands. Unsupported layer types (and symbol layers with neither a
// text-field nor an icon-image) are recorded in Skipped.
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

	// Symbol layers only.
	Placement     string                      // "point" or "line"
	TextField     func(map[string]any) string // the label for a feature's properties
	TextTransform string                      // "uppercase", "lowercase", or ""
	Bold, Italic  bool

	// TextField is nil on a symbol layer that only draws icons.
	TextOptional bool      // text-optional: keep the icon when its text does not fit
	IconImage    IconField // icon-image; nil when the layer draws no icons

	visible bool
	paint   map[string]json.RawMessage
	layout  map[string]json.RawMessage
	dyn     []dynProp // properties that depend on the feature
}

// dynProp is a paint or layout property that is evaluated per feature.
type dynProp struct {
	key  string
	kind kind
	e    expr
}

// DataDriven reports whether any of the layer's properties depend on the
// feature, so the layer has to be painted feature by feature (PaintFor, TextFor).
func (l *Layer) DataDriven() bool { return len(l.dyn) > 0 }

func (l *Layer) isDyn(key string) bool {
	for _, d := range l.dyn {
		if d.key == key {
			return true
		}
	}
	return false
}

// compileDynamic finds the properties that need a feature to evaluate.
func (l *Layer) compileDynamic() error {
	add := func(group string, props map[string]json.RawMessage) error {
		for key, raw := range props {
			if group == "layout" && key != "text-size" {
				continue
			}
			if !isDataDriven(raw) {
				continue
			}
			var v any
			if err := json.Unmarshal(raw, &v); err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
			k := kNumber
			if strings.HasSuffix(key, "-color") {
				k = kColor
			}
			e, err := compileExpr(v, k)
			if err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
			l.dyn = append(l.dyn, dynProp{key, k, e})
		}
		return nil
	}
	if err := add("paint", l.paint); err != nil {
		return err
	}
	return add("layout", l.layout)
}

// PaintFor returns the layer's paint for one feature: the zoom-level paint with
// the feature's own values for any data-driven properties.
func (l *Layer) PaintFor(zoom float64, f Feature) (Paint, error) {
	p, err := l.PaintAt(zoom)
	if err != nil {
		return p, err
	}
	ctx := Ctx{Zoom: zoom, Props: f.Properties, GeomType: f.GeomType}
	for _, d := range l.dyn {
		v := d.e(ctx)
		if v == nil {
			continue // keep the default when the expression has no answer
		}
		c, isColor := toColor(v)
		n, isNum := toNumber(v)
		switch d.key {
		case "background-color", "fill-color", "fill-extrusion-color", "line-color", "circle-color":
			if isColor {
				p.Color = c
			}
		case "background-opacity", "fill-opacity", "fill-extrusion-opacity", "line-opacity", "circle-opacity":
			if isNum {
				p.Opacity = clamp(n, 0, 1)
			}
		case "line-width":
			if isNum {
				p.Width = n
			}
		case "circle-radius":
			if isNum {
				p.Radius = n
			}
		case "circle-stroke-width":
			if isNum {
				p.StrokeWidth = n
			}
		case "circle-stroke-color":
			if isColor {
				p.StrokeColor = c
			}
		case "fill-outline-color":
			if isColor {
				p.Outline, p.HasOutline = c, true
			}
		}
	}
	return p, nil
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
	Width   float64 // line-width

	Dash       []float64   // line-dasharray, in multiples of the line width
	Outline    color.NRGBA // fill-outline-color
	HasOutline bool

	Radius      float64     // circle-radius
	StrokeColor color.NRGBA // circle-stroke-color
	StrokeWidth float64     // circle-stroke-width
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
	"symbol":     true,
	"circle":     true,
	// 3D extrusions are drawn flat, in the extrusion colour.
	"fill-extrusion": true,
}

// Default returns the style embedded in the binary.
// DefaultJSON returns the built-in style document as embedded.
func DefaultJSON() []byte { return defaultStyle }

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
		if rl.Type == "symbol" && rl.Layout["text-field"] == nil && rl.Layout["icon-image"] == nil {
			s.Skipped = append(s.Skipped, fmt.Sprintf("%s (symbol without text-field or icon-image)", rl.ID))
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

	if rl.Type == "symbol" {
		if err := compileSymbol(l, rl.Layout); err != nil {
			return nil, err
		}
	}

	if err := l.compileDynamic(); err != nil {
		return nil, err
	}

	filter, err := CompileFilter(rl.Filter)
	if err != nil {
		return nil, fmt.Errorf("filter: %w", err)
	}
	l.Filter = filter

	for _, z := range []float64{0, 24} {
		if _, err := l.PaintAt(z); err != nil {
			return nil, err
		}
		if rl.Type == "symbol" {
			if _, err := l.TextAt(z); err != nil {
				return nil, err
			}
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
	case "fill-extrusion":
		colorProp, opacityProp = "fill-extrusion-color", "fill-extrusion-opacity"
	case "line":
		colorProp, opacityProp = "line-color", "line-opacity"
	case "circle":
		colorProp, opacityProp = "circle-color", "circle-opacity"
	}

	number := func(prop string, dst *float64) error {
		raw, ok := l.paint[prop]
		if !ok || l.isDyn(prop) {
			return nil
		}
		v, err := evalNumber(raw, zoom)
		if err != nil {
			return fmt.Errorf("%s: %w", prop, err)
		}
		*dst = v
		return nil
	}
	colour := func(prop string, dst *color.NRGBA) (bool, error) {
		raw, ok := l.paint[prop]
		if !ok || l.isDyn(prop) {
			return false, nil
		}
		c, err := evalColor(raw, zoom)
		if err != nil {
			return false, fmt.Errorf("%s: %w", prop, err)
		}
		*dst = c
		return true, nil
	}

	if _, err := colour(colorProp, &p.Color); err != nil {
		return p, err
	}
	if err := number(opacityProp, &p.Opacity); err != nil {
		return p, err
	}
	p.Opacity = clamp(p.Opacity, 0, 1)

	switch l.Type {
	case "line":
		if err := number("line-width", &p.Width); err != nil {
			return p, err
		}
		if raw, ok := l.paint["line-dasharray"]; ok {
			if err := json.Unmarshal(raw, &p.Dash); err != nil {
				return p, fmt.Errorf("line-dasharray: want a list of numbers")
			}
		}
	case "fill":
		has, err := colour("fill-outline-color", &p.Outline)
		if err != nil {
			return p, err
		}
		p.HasOutline = has
	case "circle":
		p.Radius = 5
		if err := number("circle-radius", &p.Radius); err != nil {
			return p, err
		}
		if err := number("circle-stroke-width", &p.StrokeWidth); err != nil {
			return p, err
		}
		p.StrokeColor = color.NRGBA{A: 255}
		if _, err := colour("circle-stroke-color", &p.StrokeColor); err != nil {
			return p, err
		}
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
