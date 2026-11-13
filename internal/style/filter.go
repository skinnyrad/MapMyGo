package style

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

type predicate func(Feature) bool

// compileFilter compiles a Mapbox filter, in either the legacy array form
// (["==", "class", "park"]) or the expression form (["==", ["get", "class"], "park"]).
func CompileFilter(raw json.RawMessage) (func(Feature) bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil, nil
	}
	var expr any
	if err := json.Unmarshal(trimmed, &expr); err != nil {
		return nil, err
	}
	return compileBool(expr)
}

func compileBool(expr any) (predicate, error) {
	switch v := expr.(type) {
	case bool:
		return func(Feature) bool { return v }, nil
	case []any:
		return compileOperator(v)
	}
	return nil, fmt.Errorf("invalid filter %v", expr)
}

func compileOperator(arr []any) (predicate, error) {
	if len(arr) == 0 {
		return nil, fmt.Errorf("empty filter")
	}
	op, ok := arr[0].(string)
	if !ok {
		return nil, fmt.Errorf("invalid filter operator %v", arr[0])
	}

	switch op {
	case "all", "any", "none":
		preds := make([]predicate, 0, len(arr)-1)
		for _, sub := range arr[1:] {
			p, err := compileBool(sub)
			if err != nil {
				return nil, err
			}
			preds = append(preds, p)
		}
		switch op {
		case "all":
			return func(f Feature) bool {
				for _, p := range preds {
					if !p(f) {
						return false
					}
				}
				return true
			}, nil
		case "any":
			return func(f Feature) bool {
				for _, p := range preds {
					if p(f) {
						return true
					}
				}
				return false
			}, nil
		default:
			return func(f Feature) bool {
				for _, p := range preds {
					if p(f) {
						return false
					}
				}
				return true
			}, nil
		}

	case "==", "!=", "<", "<=", ">", ">=":
		if len(arr) != 3 {
			return nil, fmt.Errorf("%s: want two operands", op)
		}
		a, err := compileValue(arr[1], true)
		if err != nil {
			return nil, err
		}
		b, err := compileValue(arr[2], false)
		if err != nil {
			return nil, err
		}
		return func(f Feature) bool { return compare(op, a(f), b(f)) }, nil

	case "in", "!in":
		if len(arr) < 2 {
			return nil, fmt.Errorf("%s: want a property", op)
		}
		a, err := compileValue(arr[1], true)
		if err != nil {
			return nil, err
		}
		values := arr[2:]
		if len(arr) == 3 {
			if list, ok := arr[2].([]any); ok && len(list) > 0 && list[0] == "literal" {
				if items, ok := list[1].([]any); ok {
					values = items
				}
			}
		}
		for _, v := range values {
			if _, isExpr := v.([]any); isExpr {
				return nil, fmt.Errorf("%s: values must be literals", op)
			}
		}
		negate := op == "!in"
		return func(f Feature) bool {
			x := a(f)
			found := false
			for _, v := range values {
				if equal(x, v) {
					found = true
					break
				}
			}
			return found != negate
		}, nil

	case "has", "!has":
		if len(arr) != 2 {
			return nil, fmt.Errorf("%s: want a property", op)
		}
		key, err := propertyKey(arr[1])
		if err != nil {
			return nil, err
		}
		want := op == "has"
		return func(f Feature) bool {
			_, ok := f.Properties[key]
			return ok == want
		}, nil
	}
	// Anything else is an expression (match, case, coalesce, !, ...).
	e, err := compileCall(arr, kAny)
	if err != nil {
		return nil, fmt.Errorf("unsupported filter operator %q", op)
	}
	return func(f Feature) bool {
		return truthy(e(Ctx{Zoom: f.Zoom, Props: f.Properties, GeomType: f.GeomType}))
	}, nil
}

func propertyKey(expr any) (string, error) {
	switch v := expr.(type) {
	case string:
		return v, nil
	case []any:
		if len(v) == 2 && v[0] == "get" {
			if key, ok := v[1].(string); ok {
				return key, nil
			}
		}
	}
	return "", fmt.Errorf("invalid property reference %v", expr)
}

// compileValue compiles an operand. In legacy form a bare string in the first
// operand position names a property rather than a literal.
func compileValue(expr any, legacyProperty bool) (func(Feature) any, error) {
	switch v := expr.(type) {
	case string:
		if legacyProperty {
			return propertyAccessor(v), nil
		}
		return constant(v), nil
	case float64, bool, nil:
		return constant(v), nil
	case []any:
		if len(v) == 0 {
			return nil, fmt.Errorf("empty expression in filter")
		}
		op, _ := v[0].(string)
		switch op {
		case "get":
			key, err := propertyKey(v)
			if err != nil {
				return nil, err
			}
			return propertyAccessor(key), nil
		case "geometry-type":
			return func(f Feature) any { return f.GeomType }, nil
		case "zoom":
			return func(f Feature) any { return f.Zoom }, nil
		case "literal":
			if len(v) != 2 {
				return nil, fmt.Errorf("literal: want one value")
			}
			return constant(v[1]), nil
		}
		e, err := compileCall(v, kAny)
		if err != nil {
			return nil, fmt.Errorf("unsupported expression %q in filter", op)
		}
		return func(f Feature) any {
			return e(Ctx{Zoom: f.Zoom, Props: f.Properties, GeomType: f.GeomType})
		}, nil
	}
	return nil, fmt.Errorf("invalid filter operand %v", expr)
}

func propertyAccessor(key string) func(Feature) any {
	if key == "$type" {
		return func(f Feature) any { return f.GeomType }
	}
	return func(f Feature) any { return f.Properties[key] }
}

func constant(v any) func(Feature) any {
	return func(Feature) any { return v }
}

func normalize(v any) any {
	switch n := v.(type) {
	case int:
		return float64(n)
	case int32:
		return float64(n)
	case int64:
		return float64(n)
	case uint:
		return float64(n)
	case uint32:
		return float64(n)
	case uint64:
		return float64(n)
	case float32:
		return float64(n)
	}
	return v
}

func equal(a, b any) bool {
	a, b = normalize(a), normalize(b)
	switch av := a.(type) {
	case nil:
		return b == nil
	case float64:
		bv, ok := b.(float64)
		return ok && av == bv
	case string:
		bv, ok := b.(string)
		return ok && av == bv
	case bool:
		bv, ok := b.(bool)
		return ok && av == bv
	}
	return false
}

func compare(op string, a, b any) bool {
	switch op {
	case "==":
		return equal(a, b)
	case "!=":
		return !equal(a, b)
	}

	a, b = normalize(a), normalize(b)
	var c int
	switch av := a.(type) {
	case float64:
		bv, ok := b.(float64)
		if !ok {
			return false
		}
		switch {
		case av < bv:
			c = -1
		case av > bv:
			c = 1
		}
	case string:
		bv, ok := b.(string)
		if !ok {
			return false
		}
		c = strings.Compare(av, bv)
	default:
		return false
	}

	switch op {
	case "<":
		return c < 0
	case "<=":
		return c <= 0
	case ">":
		return c > 0
	case ">=":
		return c >= 0
	}
	return false
}
