package style

import (
	"encoding/json"
	"fmt"
	"image/color"
	"strconv"
	"strings"
)

// Text holds the resolved text properties of a symbol layer at a given zoom.
type Text struct {
	Size      float64 // in style pixels
	Color     color.NRGBA
	HaloColor color.NRGBA
	HaloWidth float64
	Opacity   float64

	MaxWidth         float64 // wrap width, in ems; 0 means never wrap
	Anchor           string  // where the text sits relative to its point
	OffsetX, OffsetY float64 // in ems
}

// TextAt resolves the layer's text size and paint at a zoom level.
func (l *Layer) TextAt(zoom float64) (Text, error) {
	t := Text{
		Size:      16,
		Color:     color.NRGBA{A: 255},
		HaloColor: color.NRGBA{},
		Opacity:   1,
		MaxWidth:  10,
		Anchor:    "center",
	}
	if raw, ok := l.layout["text-max-width"]; ok {
		v, err := evalNumber(raw, zoom)
		if err != nil {
			return t, fmt.Errorf("text-max-width: %w", err)
		}
		t.MaxWidth = v
	}
	if raw, ok := l.layout["text-anchor"]; ok {
		if err := json.Unmarshal(raw, &t.Anchor); err != nil {
			return t, fmt.Errorf("text-anchor: %w", err)
		}
		switch t.Anchor {
		case "center", "left", "right", "top", "bottom", "top-left", "top-right", "bottom-left", "bottom-right":
		default:
			return t, fmt.Errorf("text-anchor %q is not an anchor", t.Anchor)
		}
	}
	if raw, ok := l.layout["text-offset"]; ok {
		var off []float64
		if err := json.Unmarshal(raw, &off); err != nil || len(off) != 2 {
			return t, fmt.Errorf("text-offset: want [x, y]")
		}
		t.OffsetX, t.OffsetY = off[0], off[1]
	}
	if raw, ok := l.layout["text-size"]; ok && !l.isDyn("text-size") {
		v, err := evalNumber(raw, zoom)
		if err != nil {
			return t, fmt.Errorf("text-size: %w", err)
		}
		t.Size = v
	}
	if raw, ok := l.paint["text-color"]; ok && !l.isDyn("text-color") {
		c, err := evalColor(raw, zoom)
		if err != nil {
			return t, fmt.Errorf("text-color: %w", err)
		}
		t.Color = c
	}
	if raw, ok := l.paint["text-halo-color"]; ok && !l.isDyn("text-halo-color") {
		c, err := evalColor(raw, zoom)
		if err != nil {
			return t, fmt.Errorf("text-halo-color: %w", err)
		}
		t.HaloColor = c
	}
	if raw, ok := l.paint["text-halo-width"]; ok && !l.isDyn("text-halo-width") {
		v, err := evalNumber(raw, zoom)
		if err != nil {
			return t, fmt.Errorf("text-halo-width: %w", err)
		}
		t.HaloWidth = v
	}
	if raw, ok := l.paint["text-opacity"]; ok && !l.isDyn("text-opacity") {
		v, err := evalNumber(raw, zoom)
		if err != nil {
			return t, fmt.Errorf("text-opacity: %w", err)
		}
		t.Opacity = clamp(v, 0, 1)
	}
	return t, nil
}

// TextFor returns the layer's text properties for one feature.
func (l *Layer) TextFor(zoom float64, f Feature) (Text, error) {
	t, err := l.TextAt(zoom)
	if err != nil {
		return t, err
	}
	ctx := Ctx{Zoom: zoom, Props: f.Properties, GeomType: f.GeomType}
	for _, d := range l.dyn {
		v := d.e(ctx)
		if v == nil {
			continue
		}
		c, isColor := toColor(v)
		n, isNum := toNumber(v)
		switch d.key {
		case "text-size":
			if isNum {
				t.Size = n
			}
		case "text-color":
			if isColor {
				t.Color = c
			}
		case "text-halo-color":
			if isColor {
				t.HaloColor = c
			}
		case "text-halo-width":
			if isNum {
				t.HaloWidth = n
			}
		case "text-opacity":
			if isNum {
				t.Opacity = clamp(n, 0, 1)
			}
		}
	}
	return t, nil
}

// compileSymbol fills in the symbol-specific fields of l from its layout.
func compileSymbol(l *Layer, layout map[string]json.RawMessage) error {
	l.layout = layout
	l.Placement = "point"
	if raw, ok := layout["symbol-placement"]; ok {
		if err := json.Unmarshal(raw, &l.Placement); err != nil {
			return fmt.Errorf("symbol-placement: %w", err)
		}
		if l.Placement != "point" && l.Placement != "line" {
			return fmt.Errorf("symbol-placement %q: want point or line", l.Placement)
		}
	}
	if raw, ok := layout["text-field"]; ok {
		field, err := compileTextField(raw)
		if err != nil {
			return fmt.Errorf("text-field: %w", err)
		}
		l.TextField = field
	}
	if err := compileIcon(l, layout); err != nil {
		return err
	}
	if raw, ok := layout["text-optional"]; ok {
		if err := json.Unmarshal(raw, &l.TextOptional); err != nil {
			return fmt.Errorf("text-optional: %w", err)
		}
	}

	if raw, ok := layout["text-transform"]; ok {
		if err := json.Unmarshal(raw, &l.TextTransform); err != nil {
			return fmt.Errorf("text-transform: %w", err)
		}
	}
	if raw, ok := layout["text-font"]; ok {
		var fonts []string
		if err := json.Unmarshal(raw, &fonts); err != nil {
			return fmt.Errorf("text-font: %w", err)
		}
		name := strings.ToLower(strings.Join(fonts, " "))
		l.Bold = strings.Contains(name, "bold")
		l.Italic = strings.Contains(name, "italic")
	}
	return nil
}

// compileTextField compiles a text-field value: either a string with {name}
// tokens, or an expression built from get, coalesce, concat, to-string, upcase
// and downcase.
func compileTextField(raw json.RawMessage) (func(map[string]any) string, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	return compileTextExpr(v)
}

func compileTextExpr(v any) (func(map[string]any) string, error) {
	switch e := v.(type) {
	case string:
		return compileTemplate(e), nil
	case float64, bool:
		s := textValue(e)
		return func(map[string]any) string { return s }, nil
	case []any:
		if len(e) == 0 {
			return nil, fmt.Errorf("empty expression")
		}
		op, _ := e[0].(string)
		switch op {
		case "literal":
			if len(e) != 2 {
				return nil, fmt.Errorf("literal: want one value")
			}
			s := textValue(e[1])
			return func(map[string]any) string { return s }, nil
		case "get":
			key, ok := "", len(e) == 2
			if ok {
				key, ok = e[1].(string)
			}
			if !ok {
				return nil, fmt.Errorf("get: want a property name")
			}
			return func(p map[string]any) string { return textValue(p[key]) }, nil
		case "to-string", "upcase", "downcase":
			if len(e) != 2 {
				return nil, fmt.Errorf("%s: want one operand", op)
			}
			inner, err := compileTextExpr(e[1])
			if err != nil {
				return nil, err
			}
			switch op {
			case "upcase":
				return func(p map[string]any) string { return strings.ToUpper(inner(p)) }, nil
			case "downcase":
				return func(p map[string]any) string { return strings.ToLower(inner(p)) }, nil
			}
			return inner, nil
		case "coalesce", "concat":
			var parts []func(map[string]any) string
			for _, sub := range e[1:] {
				f, err := compileTextExpr(sub)
				if err != nil {
					return nil, err
				}
				parts = append(parts, f)
			}
			if op == "coalesce" {
				return func(p map[string]any) string {
					for _, f := range parts {
						if s := f(p); s != "" {
							return s
						}
					}
					return ""
				}, nil
			}
			return func(p map[string]any) string {
				var b strings.Builder
				for _, f := range parts {
					b.WriteString(f(p))
				}
				return b.String()
			}, nil
		}
		return nil, fmt.Errorf("unsupported expression %q in text-field", op)
	}
	return nil, fmt.Errorf("invalid text-field %v", v)
}

// compileTemplate handles the legacy "{name}" token form.
func compileTemplate(tmpl string) func(map[string]any) string {
	return func(p map[string]any) string {
		var b strings.Builder
		rest := tmpl
		for {
			i := strings.IndexByte(rest, '{')
			if i < 0 {
				b.WriteString(rest)
				break
			}
			j := strings.IndexByte(rest[i:], '}')
			if j < 0 {
				b.WriteString(rest)
				break
			}
			b.WriteString(rest[:i])
			b.WriteString(textValue(p[rest[i+1:i+j]]))
			rest = rest[i+j+1:]
		}
		return strings.TrimSpace(b.String())
	}
}

func textValue(v any) string {
	switch n := v.(type) {
	case nil:
		return ""
	case string:
		return n
	case float64:
		return strconv.FormatFloat(n, 'f', -1, 64)
	case int:
		return strconv.Itoa(n)
	case int64:
		return strconv.FormatInt(n, 10)
	case uint64:
		return strconv.FormatUint(n, 10)
	case bool:
		return strconv.FormatBool(n)
	}
	return fmt.Sprint(v)
}
