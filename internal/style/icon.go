package style

import (
	"encoding/json"
	"fmt"
)

// IconField picks the icon for a feature. has reports whether a sprite sheet has
// an icon of a given name; the result is "" when no available icon applies.
type IconField func(props map[string]any, has func(name string) bool) string

// compileIcon reads icon-image from a symbol layer's layout.
func compileIcon(l *Layer, layout map[string]json.RawMessage) error {
	raw, ok := layout["icon-image"]
	if !ok {
		return nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return fmt.Errorf("icon-image: %w", err)
	}
	f, err := compileIconExpr(v)
	if err != nil {
		return fmt.Errorf("icon-image: %w", err)
	}
	l.IconImage = f
	return nil
}

// compileIconExpr compiles an icon-image value: a name (or a legacy "{class}"
// template), or an expression built from get, literal, image and coalesce.
// ["image", name] is the name only when the sheet has it, so a coalesce can fall
// back to another icon.
func compileIconExpr(v any) (IconField, error) {
	switch e := v.(type) {
	case string:
		name := compileTemplate(e)
		return func(p map[string]any, has func(string) bool) string {
			if n := name(p); has(n) {
				return n
			}
			return ""
		}, nil
	case []any:
		if len(e) == 0 {
			return nil, fmt.Errorf("empty expression")
		}
		op, _ := e[0].(string)
		switch op {
		case "literal", "get", "to-string":
			text, err := compileTextExpr(e)
			if err != nil {
				return nil, err
			}
			return func(p map[string]any, _ func(string) bool) string { return text(p) }, nil
		case "image":
			if len(e) != 2 {
				return nil, fmt.Errorf("image: want one operand")
			}
			inner, err := compileIconExpr(e[1])
			if err != nil {
				return nil, err
			}
			return func(p map[string]any, has func(string) bool) string {
				if n := inner(p, has); has(n) {
					return n
				}
				return ""
			}, nil
		case "coalesce":
			var parts []IconField
			for _, sub := range e[1:] {
				f, err := compileIconExpr(sub)
				if err != nil {
					return nil, err
				}
				parts = append(parts, f)
			}
			return func(p map[string]any, has func(string) bool) string {
				for _, f := range parts {
					if n := f(p, has); n != "" {
						return n
					}
				}
				return ""
			}, nil
		}
		return nil, fmt.Errorf("unsupported expression %q", op)
	}
	return nil, fmt.Errorf("invalid icon-image %v", v)
}

// IconSizeAt is the layer's icon-size at a zoom: a multiplier of the icon's
// native size (1 when the layer does not set it).
func (l *Layer) IconSizeAt(zoom float64) (float64, error) {
	raw, ok := l.layout["icon-size"]
	if !ok {
		return 1, nil
	}
	v, err := evalNumber(raw, zoom)
	if err != nil {
		return 1, fmt.Errorf("icon-size: %w", err)
	}
	return v, nil
}
