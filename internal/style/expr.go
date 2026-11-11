package style

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image/color"
	"math"
	"strconv"
	"strings"
)

func evalNumber(raw json.RawMessage, zoom float64) (float64, error) {
	return evalValue(raw, zoom, parseNumber, lerpFloat)
}

func evalColor(raw json.RawMessage, zoom float64) (color.NRGBA, error) {
	return evalValue(raw, zoom, parseColor, lerpColor)
}

// evalValue resolves a paint property. Literals are returned directly; the
// zoom-dependent expressions "interpolate" and "step" are evaluated at zoom.
// Data-driven expressions are rejected.
func evalValue[T any](raw json.RawMessage, zoom float64, parse func(json.RawMessage) (T, error), lerp func(a, b T, t float64) T) (T, error) {
	var zero T
	if trimmed := bytes.TrimSpace(raw); len(trimmed) == 0 || trimmed[0] != '[' {
		return parse(raw)
	}

	var arr []json.RawMessage
	if err := json.Unmarshal(raw, &arr); err != nil {
		return zero, fmt.Errorf("invalid expression: %w", err)
	}
	if len(arr) == 0 {
		return zero, fmt.Errorf("empty expression")
	}
	var op string
	if err := json.Unmarshal(arr[0], &op); err != nil {
		return zero, fmt.Errorf("invalid expression operator: %s", arr[0])
	}

	switch op {
	case "interpolate":
		return interpolate(arr, zoom, parse, lerp)
	case "step":
		return step(arr, zoom, parse)
	case "literal":
		if len(arr) != 2 {
			return zero, fmt.Errorf("literal: want one value")
		}
		return parse(arr[1])
	}
	return zero, fmt.Errorf("unsupported expression %q (only zoom-based expressions are supported)", op)
}

func interpolate[T any](arr []json.RawMessage, zoom float64, parse func(json.RawMessage) (T, error), lerp func(a, b T, t float64) T) (T, error) {
	var zero T
	if len(arr) < 5 || (len(arr)-3)%2 != 0 {
		return zero, fmt.Errorf("interpolate: want type, input, and stop/value pairs")
	}

	var kind []json.RawMessage
	if err := json.Unmarshal(arr[1], &kind); err != nil || len(kind) == 0 {
		return zero, fmt.Errorf("interpolate: invalid interpolation type")
	}
	var name string
	if err := json.Unmarshal(kind[0], &name); err != nil {
		return zero, fmt.Errorf("interpolate: invalid interpolation type")
	}
	base := 1.0
	switch name {
	case "linear":
	case "exponential":
		if len(kind) < 2 {
			return zero, fmt.Errorf("interpolate: exponential needs a base")
		}
		if err := json.Unmarshal(kind[1], &base); err != nil {
			return zero, fmt.Errorf("interpolate: invalid base: %w", err)
		}
	default:
		return zero, fmt.Errorf("unsupported interpolation %q", name)
	}
	if !isZoomInput(arr[2]) {
		return zero, fmt.Errorf("interpolate: input must be [\"zoom\"]")
	}

	n := (len(arr) - 3) / 2
	stops := make([]float64, n)
	vals := make([]T, n)
	for i := 0; i < n; i++ {
		if err := json.Unmarshal(arr[3+2*i], &stops[i]); err != nil {
			return zero, fmt.Errorf("interpolate: stop: %w", err)
		}
		v, err := parse(arr[4+2*i])
		if err != nil {
			return zero, err
		}
		vals[i] = v
	}

	last := n - 1
	if zoom <= stops[0] {
		return vals[0], nil
	}
	if zoom >= stops[last] {
		return vals[last], nil
	}
	for i := 0; i < last; i++ {
		if zoom < stops[i+1] {
			t := interpolationFactor(zoom, stops[i], stops[i+1], base)
			return lerp(vals[i], vals[i+1], t), nil
		}
	}
	return vals[last], nil
}

func step[T any](arr []json.RawMessage, zoom float64, parse func(json.RawMessage) (T, error)) (T, error) {
	var zero T
	if len(arr) < 3 || (len(arr)-3)%2 != 0 {
		return zero, fmt.Errorf("step: want input, default, and stop/value pairs")
	}
	if !isZoomInput(arr[1]) {
		return zero, fmt.Errorf("step: input must be [\"zoom\"]")
	}
	result, err := parse(arr[2])
	if err != nil {
		return zero, err
	}
	for i := 3; i+1 < len(arr); i += 2 {
		var stop float64
		if err := json.Unmarshal(arr[i], &stop); err != nil {
			return zero, fmt.Errorf("step: stop: %w", err)
		}
		if zoom < stop {
			break
		}
		if result, err = parse(arr[i+1]); err != nil {
			return zero, err
		}
	}
	return result, nil
}

func isZoomInput(raw json.RawMessage) bool {
	var arr []string
	if err := json.Unmarshal(raw, &arr); err != nil {
		return false
	}
	return len(arr) == 1 && arr[0] == "zoom"
}

func interpolationFactor(zoom, lo, hi, base float64) float64 {
	if hi == lo {
		return 0
	}
	if base == 1 {
		return (zoom - lo) / (hi - lo)
	}
	return (math.Pow(base, zoom-lo) - 1) / (math.Pow(base, hi-lo) - 1)
}

func parseNumber(raw json.RawMessage) (float64, error) {
	var v float64
	if err := json.Unmarshal(raw, &v); err != nil {
		return 0, fmt.Errorf("expected a number, got %s", raw)
	}
	return v, nil
}

func parseColor(raw json.RawMessage) (color.NRGBA, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return color.NRGBA{}, fmt.Errorf("expected a color string, got %s", raw)
	}
	return parseColorString(s)
}

func lerpFloat(a, b, t float64) float64 {
	return a + (b-a)*t
}

func lerpColor(a, b color.NRGBA, t float64) color.NRGBA {
	mix := func(x, y uint8) uint8 {
		return uint8(math.Round(float64(x) + (float64(y)-float64(x))*t))
	}
	return color.NRGBA{R: mix(a.R, b.R), G: mix(a.G, b.G), B: mix(a.B, b.B), A: mix(a.A, b.A)}
}

func parseColorString(s string) (color.NRGBA, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	switch s {
	case "transparent":
		return color.NRGBA{}, nil
	case "black":
		return color.NRGBA{A: 255}, nil
	case "white":
		return color.NRGBA{R: 255, G: 255, B: 255, A: 255}, nil
	}
	switch {
	case strings.HasPrefix(s, "#"):
		return parseHexColor(s[1:])
	case strings.HasPrefix(s, "rgb(") || strings.HasPrefix(s, "rgba("):
		return parseRGBColor(s)
	}
	return color.NRGBA{}, fmt.Errorf("unsupported color %q", s)
}

func parseHexColor(h string) (color.NRGBA, error) {
	if len(h) == 3 || len(h) == 4 {
		var b strings.Builder
		for _, c := range h {
			b.WriteRune(c)
			b.WriteRune(c)
		}
		h = b.String()
	}
	if len(h) != 6 && len(h) != 8 {
		return color.NRGBA{}, fmt.Errorf("invalid hex color #%s", h)
	}
	vals := [4]uint8{0, 0, 0, 255}
	for i := 0; i < len(h)/2; i++ {
		v, err := strconv.ParseUint(h[2*i:2*i+2], 16, 8)
		if err != nil {
			return color.NRGBA{}, fmt.Errorf("invalid hex color #%s", h)
		}
		vals[i] = uint8(v)
	}
	return color.NRGBA{R: vals[0], G: vals[1], B: vals[2], A: vals[3]}, nil
}

func parseRGBColor(s string) (color.NRGBA, error) {
	open := strings.IndexByte(s, '(')
	end := strings.LastIndexByte(s, ')')
	if open < 0 || end < open {
		return color.NRGBA{}, fmt.Errorf("invalid color %q", s)
	}
	parts := strings.Split(s[open+1:end], ",")
	if len(parts) != 3 && len(parts) != 4 {
		return color.NRGBA{}, fmt.Errorf("invalid color %q", s)
	}
	var comps [3]float64
	for i := 0; i < 3; i++ {
		v, err := strconv.ParseFloat(strings.TrimSpace(parts[i]), 64)
		if err != nil {
			return color.NRGBA{}, fmt.Errorf("invalid color %q", s)
		}
		comps[i] = clamp(v, 0, 255)
	}
	alpha := 1.0
	if len(parts) == 4 {
		v, err := strconv.ParseFloat(strings.TrimSpace(parts[3]), 64)
		if err != nil {
			return color.NRGBA{}, fmt.Errorf("invalid color %q", s)
		}
		alpha = clamp(v, 0, 1)
	}
	return color.NRGBA{
		R: uint8(math.Round(comps[0])),
		G: uint8(math.Round(comps[1])),
		B: uint8(math.Round(comps[2])),
		A: uint8(math.Round(alpha * 255)),
	}, nil
}
