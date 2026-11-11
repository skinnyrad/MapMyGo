package cli

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/charmbracelet/huh"

	"mapmygo/internal/config"
	"mapmygo/internal/scan"
)

// Operators offered in the rule builder, keyed by the Mapbox filter operator.
const (
	opIs       = "=="
	opIsNot    = "!="
	opOneOf    = "in"
	opNotOneOf = "!in"
	opHas      = "has"
	opNotHas   = "!has"
)

var operatorLabels = map[string]string{
	opIs:       "is",
	opIsNot:    "is not",
	opOneOf:    "is one of",
	opNotOneOf: "is not one of",
	opHas:      "has",
	opNotHas:   "does not have",
}

func rulesField(cfg *config.Config, schema *scan.Schema) field {
	return field{
		label: "Modify rules",
		show:  func() string { return fmt.Sprintf("%d defined", len(cfg.Modify)) },
		edit: func() error {
			if schema == nil {
				return errors.New("rules need a tile file to choose from")
			}
			return editRules(cfg, schema)
		},
	}
}

// editRules lists the rules and lets the user add, delete, or clear them.
func editRules(cfg *config.Config, schema *scan.Schema) error {
	for {
		opts := []huh.Option[string]{huh.NewOption("Add rule", "add")}
		if len(cfg.Modify) > 0 {
			opts = append(opts, huh.NewOption("Clear all rules", "clear"))
		}
		for i, r := range cfg.Modify {
			opts = append(opts, huh.NewOption(describeRule(r), fmt.Sprint("rule", i)))
		}
		opts = append(opts, huh.NewOption("Back", "back"))

		var choice string
		if err := huh.NewSelect[string]().Title("Modify rules (select a rule to delete it)").Options(opts...).Value(&choice).Run(); err != nil {
			return err
		}
		switch {
		case choice == "back":
			return nil
		case choice == "clear":
			cfg.Modify = nil
		case choice == "add":
			r, err := newRule(schema)
			if err != nil {
				return err
			}
			cfg.Modify = append(cfg.Modify, r)
		case strings.HasPrefix(choice, "rule"):
			idx, _ := strconv.Atoi(strings.TrimPrefix(choice, "rule"))
			var remove bool
			if err := huh.NewConfirm().Title("Delete this rule?\n" + describeRule(cfg.Modify[idx])).
				Affirmative("Delete").Negative("Keep").Value(&remove).Run(); err != nil {
				return err
			}
			if remove {
				cfg.Modify = append(cfg.Modify[:idx], cfg.Modify[idx+1:]...)
			}
		}
	}
}

// newRule builds one rule entirely from choices offered by the scanned file.
func newRule(schema *scan.Schema) (config.Rule, error) {
	if len(schema.Layers) == 0 {
		return config.Rule{}, errors.New("the tile file has no layers")
	}

	layerOpts := make([]huh.Option[int], 0, len(schema.Layers))
	for i, l := range schema.Layers {
		layerOpts = append(layerOpts, huh.NewOption(fmt.Sprintf("%s (%d features)", l.Name, l.Features), i))
	}
	var li int
	if err := huh.NewSelect[int]().Title("Layer").Options(layerOpts...).Value(&li).Run(); err != nil {
		return config.Rule{}, err
	}
	layer := schema.Layers[li]

	const whole, byField = 0, 1
	var mode int
	if err := huh.NewSelect[int]().Title("Which features in "+layer.Name+"?").Options(
		huh.NewOption("All features in the layer", whole),
		huh.NewOption("Only features matching a property", byField),
	).Value(&mode).Run(); err != nil {
		return config.Rule{}, err
	}

	rule := config.Rule{Layer: layer.Name, Action: "remove"}
	if mode == byField {
		where, err := buildFilter(layer)
		if err != nil {
			return config.Rule{}, err
		}
		rule.Where = where
	}

	zooms := schema.Zooms
	if len(zooms) == 0 {
		return config.Rule{}, errors.New("the tile file has no tiles")
	}
	minZoom, maxZoom := zooms[0], zooms[len(zooms)-1]
	if err := huh.NewSelect[int]().Title("Lowest zoom to apply the rule at").Options(zoomOptions(zooms, 0)...).Value(&minZoom).Run(); err != nil {
		return config.Rule{}, err
	}
	if maxZoom < minZoom {
		maxZoom = minZoom
	}
	if err := huh.NewSelect[int]().Title("Highest zoom to apply the rule at").Options(zoomOptions(zooms, minZoom)...).Value(&maxZoom).Run(); err != nil {
		return config.Rule{}, err
	}
	rule.Zoom = []int{minZoom, maxZoom}
	return rule, nil
}

func zoomOptions(zooms []int, from int) []huh.Option[int] {
	var opts []huh.Option[int]
	for _, z := range zooms {
		if z >= from {
			opts = append(opts, huh.NewOption(strconv.Itoa(z), z))
		}
	}
	return opts
}

// buildFilter asks for a property, an operator, and values, and returns a Mapbox filter.
func buildFilter(layer scan.Layer) (any, error) {
	if len(layer.Fields) == 0 {
		return nil, fmt.Errorf("layer %s has no properties to filter on", layer.Name)
	}
	fieldOpts := make([]huh.Option[int], 0, len(layer.Fields))
	for i, f := range layer.Fields {
		label := f.Name
		if f.TooMany {
			label += " (too many values to list)"
		} else {
			label += fmt.Sprintf(" (%d values)", len(f.Values))
		}
		fieldOpts = append(fieldOpts, huh.NewOption(label, i))
	}
	var fi int
	if err := huh.NewSelect[int]().Title("Property").Options(fieldOpts...).Value(&fi).Run(); err != nil {
		return nil, err
	}
	field := layer.Fields[fi]

	var opOpts []huh.Option[string]
	if field.TooMany {
		opOpts = []huh.Option[string]{
			huh.NewOption(operatorLabels[opHas], opHas),
			huh.NewOption(operatorLabels[opNotHas], opNotHas),
		}
	} else {
		for _, op := range []string{opIs, opIsNot, opOneOf, opNotOneOf, opHas, opNotHas} {
			opOpts = append(opOpts, huh.NewOption(operatorLabels[op], op))
		}
	}
	var op string
	if err := huh.NewSelect[string]().Title("Condition on " + field.Name).Options(opOpts...).Value(&op).Run(); err != nil {
		return nil, err
	}
	if op == opHas || op == opNotHas {
		return []any{op, field.Name}, nil
	}

	valueOpts := make([]huh.Option[int], 0, len(field.Values))
	for i, v := range field.Values {
		valueOpts = append(valueOpts, huh.NewOption(fmt.Sprintf("%s (%d)", v.Display, v.Count), i))
	}
	if op == opIs || op == opIsNot {
		var vi int
		if err := huh.NewSelect[int]().Title("Value").Options(valueOpts...).Value(&vi).Run(); err != nil {
			return nil, err
		}
		return []any{op, field.Name, field.Values[vi].Raw}, nil
	}

	var picked []int
	if err := huh.NewMultiSelect[int]().Title("Values (space to select, enter to confirm)").Options(valueOpts...).Value(&picked).Run(); err != nil {
		return nil, err
	}
	if len(picked) == 0 {
		return nil, errors.New("choose at least one value")
	}
	out := []any{op, field.Name}
	for _, vi := range picked {
		out = append(out, field.Values[vi].Raw)
	}
	return out, nil
}

// describeRule renders a rule as a sentence for the rule list.
func describeRule(r config.Rule) string {
	what := "all features"
	if list, ok := r.Where.([]any); ok && len(list) >= 2 {
		op, _ := list[0].(string)
		name, _ := list[1].(string)
		label := operatorLabels[op]
		if label == "" {
			label = op
		}
		what = name + " " + label
		if len(list) > 2 {
			var vals []string
			for _, v := range list[2:] {
				vals = append(vals, fmt.Sprint(v))
			}
			what += " " + strings.Join(vals, ", ")
		}
	}
	zoom := "all zooms"
	if len(r.Zoom) == 2 {
		zoom = fmt.Sprintf("zoom %d-%d", r.Zoom[0], r.Zoom[1])
	}
	return fmt.Sprintf("%s: remove %s, %s", r.Layer, what, zoom)
}
