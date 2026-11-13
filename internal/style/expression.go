package style

import (
	"encoding/json"
	"fmt"
	"image/color"
	"math"
	"strconv"
	"strings"
)

// This is the general (data-driven) expression evaluator. Properties that only
// depend on the zoom level are handled by evalValue in expr.go, which is
// cheaper; anything that looks at a feature's properties goes through here.

// Ctx is what an expression is evaluated against.
type Ctx struct {
	Zoom     float64
	Props    map[string]any
	GeomType string
}

type expr func(Ctx) any

// kind says how string and number literals in output positions are read.
type kind int

const (
	kAny    kind = iota // strings stay strings
	kNumber             // outputs are numbers
	kColor              // string outputs are colours
)

func constE(v any) expr { return func(Ctx) any { return v } }

// isDataDriven reports whether a property value needs a feature to evaluate:
// anything other than a literal or a zoom-only interpolate/step.
func isDataDriven(raw json.RawMessage) bool {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return false
	}
	var walk func(v any) bool
	walk = func(v any) bool {
		arr, ok := v.([]any)
		if !ok || len(arr) == 0 {
			return false
		}
		op, isOp := arr[0].(string)
		if !isOp {
			return false
		}
		switch op {
		case "literal", "zoom", "linear", "exponential":
			return false
		case "interpolate":
			if len(arr) < 3 || !isZoom(arr[2]) {
				return true
			}
			arr = arr[3:]
		case "step":
			if len(arr) < 3 || !isZoom(arr[1]) {
				return true
			}
			arr = arr[2:]
		default:
			return true
		}
		for _, sub := range arr {
			if walk(sub) {
				return true
			}
		}
		return false
	}
	return walk(v)
}

func isZoom(v any) bool {
	a, ok := v.([]any)
	return ok && len(a) == 1 && a[0] == "zoom"
}

// compileExpr compiles a style expression whose outputs are of kind k.
func compileExpr(v any, k kind) (expr, error) {
	switch e := v.(type) {
	case string:
		if k == kColor {
			c, err := parseColorString(e)
			if err != nil {
				return nil, err
			}
			return constE(c), nil
		}
		return constE(e), nil
	case float64, bool, nil:
		return constE(e), nil
	case []any:
		return compileCall(e, k)
	}
	return nil, fmt.Errorf("invalid expression %v", v)
}

func compileArgs(args []any, k kind) ([]expr, error) {
	out := make([]expr, len(args))
	for i, a := range args {
		e, err := compileExpr(a, k)
		if err != nil {
			return nil, err
		}
		out[i] = e
	}
	return out, nil
}

func truthy(v any) bool {
	switch b := v.(type) {
	case bool:
		return b
	case nil:
		return false
	case float64:
		return b != 0
	case string:
		return b != ""
	}
	return true
}

func toNumber(v any) (float64, bool) {
	switch n := normalize(v).(type) {
	case float64:
		return n, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f, err == nil
	case bool:
		if n {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

func toColor(v any) (color.NRGBA, bool) {
	switch c := v.(type) {
	case color.NRGBA:
		return c, true
	case string:
		c2, err := parseColorString(c)
		return c2, err == nil
	}
	return color.NRGBA{}, false
}

func compileCall(arr []any, k kind) (expr, error) {
	if len(arr) == 0 {
		return nil, fmt.Errorf("empty expression")
	}
	op, ok := arr[0].(string)
	if !ok {
		return nil, fmt.Errorf("invalid expression operator %v", arr[0])
	}
	args := arr[1:]

	switch op {
	case "literal":
		if len(args) != 1 {
			return nil, fmt.Errorf("literal: want one value")
		}
		return constE(args[0]), nil
	case "zoom":
		return func(c Ctx) any { return c.Zoom }, nil
	case "geometry-type":
		return func(c Ctx) any { return c.GeomType }, nil
	case "get", "has", "!has":
		if len(args) != 1 {
			return nil, fmt.Errorf("%s: want a property name", op)
		}
		key, ok := args[0].(string)
		if !ok {
			return nil, fmt.Errorf("%s: want a property name", op)
		}
		switch op {
		case "get":
			return func(c Ctx) any { return normalize(c.Props[key]) }, nil
		case "has":
			return func(c Ctx) any { _, ok := c.Props[key]; return ok }, nil
		}
		return func(c Ctx) any { _, ok := c.Props[key]; return !ok }, nil

	case "==", "!=", "<", "<=", ">", ">=":
		if len(args) != 2 {
			return nil, fmt.Errorf("%s: want two operands", op)
		}
		ops, err := compileArgs(args, kAny)
		if err != nil {
			return nil, err
		}
		return func(c Ctx) any { return compare(op, ops[0](c), ops[1](c)) }, nil

	case "!":
		if len(args) != 1 {
			return nil, fmt.Errorf("!: want one operand")
		}
		ops, err := compileArgs(args, kAny)
		if err != nil {
			return nil, err
		}
		return func(c Ctx) any { return !truthy(ops[0](c)) }, nil

	case "all", "any", "none":
		ops, err := compileArgs(args, kAny)
		if err != nil {
			return nil, err
		}
		return func(c Ctx) any {
			for _, o := range ops {
				t := truthy(o(c))
				switch {
				case op == "all" && !t:
					return false
				case op == "any" && t:
					return true
				case op == "none" && t:
					return false
				}
			}
			return op != "any"
		}, nil

	case "case":
		if len(args) < 3 || len(args)%2 == 0 {
			return nil, fmt.Errorf("case: want condition/output pairs and a fallback")
		}
		var conds, outs []expr
		for i := 0; i+1 < len(args); i += 2 {
			cond, err := compileExpr(args[i], kAny)
			if err != nil {
				return nil, err
			}
			out, err := compileExpr(args[i+1], k)
			if err != nil {
				return nil, err
			}
			conds, outs = append(conds, cond), append(outs, out)
		}
		fallback, err := compileExpr(args[len(args)-1], k)
		if err != nil {
			return nil, err
		}
		return func(c Ctx) any {
			for i, cond := range conds {
				if truthy(cond(c)) {
					return outs[i](c)
				}
			}
			return fallback(c)
		}, nil

	case "match":
		if len(args) < 4 || len(args)%2 != 0 {
			return nil, fmt.Errorf("match: want an input, label/output pairs, and a fallback")
		}
		input, err := compileExpr(args[0], kAny)
		if err != nil {
			return nil, err
		}
		type arm struct {
			labels []any
			out    expr
		}
		var arms []arm
		for i := 1; i+1 < len(args); i += 2 {
			labels, isList := args[i].([]any)
			if !isList {
				labels = []any{args[i]}
			}
			out, err := compileExpr(args[i+1], k)
			if err != nil {
				return nil, err
			}
			arms = append(arms, arm{labels, out})
		}
		fallback, err := compileExpr(args[len(args)-1], k)
		if err != nil {
			return nil, err
		}
		return func(c Ctx) any {
			x := input(c)
			for _, a := range arms {
				for _, l := range a.labels {
					if equal(x, l) {
						return a.out(c)
					}
				}
			}
			return fallback(c)
		}, nil

	case "coalesce":
		ops, err := compileArgs(args, k)
		if err != nil {
			return nil, err
		}
		return func(c Ctx) any {
			for _, o := range ops {
				if v := o(c); v != nil {
					return v
				}
			}
			return nil
		}, nil

	case "step":
		if len(args) < 2 || len(args)%2 != 0 {
			return nil, fmt.Errorf("step: want an input, a default, and stop/output pairs")
		}
		input, err := compileExpr(args[0], kNumber)
		if err != nil {
			return nil, err
		}
		base, err := compileExpr(args[1], k)
		if err != nil {
			return nil, err
		}
		var stops []float64
		var outs []expr
		for i := 2; i+1 < len(args); i += 2 {
			s, ok := args[i].(float64)
			if !ok {
				return nil, fmt.Errorf("step: stops must be numbers")
			}
			o, err := compileExpr(args[i+1], k)
			if err != nil {
				return nil, err
			}
			stops, outs = append(stops, s), append(outs, o)
		}
		return func(c Ctx) any {
			x, ok := toNumber(input(c))
			if !ok {
				return base(c)
			}
			out := base
			for i, s := range stops {
				if x < s {
					break
				}
				out = outs[i]
			}
			return out(c)
		}, nil

	case "interpolate":
		return compileInterpolate(args, k)

	case "+", "*", "min", "max":
		ops, err := compileArgs(args, kNumber)
		if err != nil {
			return nil, err
		}
		return func(c Ctx) any {
			var acc float64
			for i, o := range ops {
				x, ok := toNumber(o(c))
				if !ok {
					return nil
				}
				switch {
				case i == 0:
					acc = x
				case op == "+":
					acc += x
				case op == "*":
					acc *= x
				case op == "min":
					acc = math.Min(acc, x)
				default:
					acc = math.Max(acc, x)
				}
			}
			return acc
		}, nil

	case "-", "/", "%", "^":
		ops, err := compileArgs(args, kNumber)
		if err != nil {
			return nil, err
		}
		if len(ops) != 2 && !(op == "-" && len(ops) == 1) {
			return nil, fmt.Errorf("%s: wrong number of operands", op)
		}
		return func(c Ctx) any {
			a, ok := toNumber(ops[0](c))
			if !ok {
				return nil
			}
			if len(ops) == 1 {
				return -a
			}
			b, ok := toNumber(ops[1](c))
			if !ok {
				return nil
			}
			switch op {
			case "-":
				return a - b
			case "/":
				return a / b
			case "%":
				return math.Mod(a, b)
			}
			return math.Pow(a, b)
		}, nil

	case "abs", "ceil", "floor", "round", "sqrt":
		ops, err := compileArgs(args, kNumber)
		if err != nil || len(ops) != 1 {
			return nil, fmt.Errorf("%s: want one number", op)
		}
		fn := map[string]func(float64) float64{"abs": math.Abs, "ceil": math.Ceil, "floor": math.Floor, "round": math.Round, "sqrt": math.Sqrt}[op]
		return func(c Ctx) any {
			if x, ok := toNumber(ops[0](c)); ok {
				return fn(x)
			}
			return nil
		}, nil

	case "to-number":
		ops, err := compileArgs(args, kAny)
		if err != nil {
			return nil, err
		}
		return func(c Ctx) any {
			for _, o := range ops {
				if x, ok := toNumber(o(c)); ok {
					return x
				}
			}
			return nil
		}, nil

	case "to-boolean":
		ops, err := compileArgs(args, kAny)
		if err != nil || len(ops) != 1 {
			return nil, fmt.Errorf("to-boolean: want one operand")
		}
		return func(c Ctx) any { return truthy(ops[0](c)) }, nil

	case "to-string", "upcase", "downcase", "concat":
		ops, err := compileArgs(args, kAny)
		if err != nil {
			return nil, err
		}
		return func(c Ctx) any {
			var b strings.Builder
			for _, o := range ops {
				b.WriteString(textValue(o(c)))
			}
			switch op {
			case "upcase":
				return strings.ToUpper(b.String())
			case "downcase":
				return strings.ToLower(b.String())
			}
			return b.String()
		}, nil

	case "to-color":
		ops, err := compileArgs(args, kAny)
		if err != nil {
			return nil, err
		}
		return func(c Ctx) any {
			for _, o := range ops {
				if col, ok := toColor(o(c)); ok {
					return col
				}
			}
			return nil
		}, nil

	case "rgb", "rgba":
		ops, err := compileArgs(args, kNumber)
		if err != nil || len(ops) != map[string]int{"rgb": 3, "rgba": 4}[op] {
			return nil, fmt.Errorf("%s: wrong number of operands", op)
		}
		return func(c Ctx) any {
			var v [4]float64
			v[3] = 1
			for i, o := range ops {
				x, ok := toNumber(o(c))
				if !ok {
					return nil
				}
				v[i] = x
			}
			return color.NRGBA{R: uint8(clamp(v[0], 0, 255)), G: uint8(clamp(v[1], 0, 255)), B: uint8(clamp(v[2], 0, 255)), A: uint8(clamp(v[3], 0, 1) * 255)}
		}, nil
	}
	return nil, fmt.Errorf("unsupported expression %q", op)
}

func compileInterpolate(args []any, k kind) (expr, error) {
	if k == kAny {
		return nil, fmt.Errorf("interpolate: only numbers and colours can be interpolated")
	}
	if len(args) < 4 || len(args)%2 != 0 {
		return nil, fmt.Errorf("interpolate: want a type, an input, and stop/output pairs")
	}
	kindArr, ok := args[0].([]any)
	if !ok || len(kindArr) == 0 {
		return nil, fmt.Errorf("interpolate: invalid interpolation type")
	}
	base := 1.0
	switch kindArr[0] {
	case "linear":
	case "exponential":
		b, ok := 0.0, len(kindArr) == 2
		if ok {
			b, ok = kindArr[1].(float64)
		}
		if !ok {
			return nil, fmt.Errorf("interpolate: exponential needs a base")
		}
		base = b
	default:
		return nil, fmt.Errorf("unsupported interpolation %v", kindArr[0])
	}
	input, err := compileExpr(args[1], kNumber)
	if err != nil {
		return nil, err
	}
	var stops []float64
	var outs []expr
	for i := 2; i+1 < len(args); i += 2 {
		s, ok := args[i].(float64)
		if !ok {
			return nil, fmt.Errorf("interpolate: stops must be numbers")
		}
		o, err := compileExpr(args[i+1], k)
		if err != nil {
			return nil, err
		}
		stops, outs = append(stops, s), append(outs, o)
	}
	return func(c Ctx) any {
		x, ok := toNumber(input(c))
		if !ok {
			return nil
		}
		last := len(stops) - 1
		if x <= stops[0] {
			return outs[0](c)
		}
		if x >= stops[last] {
			return outs[last](c)
		}
		for i := 0; i < last; i++ {
			if x < stops[i+1] {
				t := interpolationFactor(x, stops[i], stops[i+1], base)
				a, b := outs[i](c), outs[i+1](c)
				if k == kColor {
					ca, ok1 := toColor(a)
					cb, ok2 := toColor(b)
					if !ok1 || !ok2 {
						return nil
					}
					return lerpColor(ca, cb, t)
				}
				na, ok1 := toNumber(a)
				nb, ok2 := toNumber(b)
				if !ok1 || !ok2 {
					return nil
				}
				return lerpFloat(na, nb, t)
			}
		}
		return outs[last](c)
	}, nil
}
