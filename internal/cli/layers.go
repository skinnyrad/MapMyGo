package cli

import (
	"fmt"
	"sort"
	"strings"

	"github.com/charmbracelet/huh"

	"mapmygo/internal/classify"
	"mapmygo/internal/config"
)

// The layer screens of the menu. A layer is on or off and starts at some zoom,
// and each kind of feature in it (each class: motorway, motorway_link,
// residential, footway...) starts at its own zoom or is hidden. Every value starts
// as tilemaker's, so the screens show tilemaker's choices and what has been
// changed from them.

// layerNames returns the layers in the order of the kinds table, which keeps
// roads, water and the rest together the way the table lists them.
func layerNames(cfg *config.Config) []string {
	var out []string
	seen := map[string]bool{}
	for _, k := range classify.Kinds {
		if !seen[k.Layer] {
			seen[k.Layer] = true
			out = append(out, k.Layer)
		}
	}
	// Any layer in the configuration that the table does not list, last.
	var extra []string
	for n := range cfg.Layers {
		if !seen[n] {
			extra = append(extra, n)
		}
	}
	sort.Strings(extra)
	return append(out, extra...)
}

// layerClasses returns the names of a layer's classes in the order of the table:
// tilemaker's order, which for roads runs from the biggest to the smallest.
func layerClasses(layer string) []string {
	var out []string
	for _, k := range classify.Kinds {
		if k.Layer == layer {
			out = append(out, k.Name())
		}
	}
	return out
}

// classZoom returns a class's setting, or its default when the configuration has
// none.
func classZoom(cfg *config.Config, layer, class string) config.Zoom {
	if z, ok := cfg.Layers[layer].Classes[class]; ok {
		return z
	}
	return defaultClassZoom(layer, class)
}

func defaultClassZoom(layer, class string) config.Zoom {
	return config.Default().Layers[layer].Classes[class]
}

// zoomText writes a zoom for the menu: z9, or hidden.
func zoomText(z config.Zoom) string {
	if z.Off {
		return "hidden"
	}
	return fmt.Sprintf("z%d", z.Zoom)
}

// classText is a class's row: its zoom, and the default when it has been changed.
func classText(cfg *config.Config, layer, class string) string {
	z, def := classZoom(cfg, layer, class), defaultClassZoom(layer, class)
	if z == def {
		return zoomText(z)
	}
	return fmt.Sprintf("%s   (default %s)", zoomText(z), zoomText(def))
}

// changedClasses counts the classes of a layer that differ from the defaults.
func changedClasses(cfg *config.Config, layer string) int {
	n := 0
	for _, c := range layerClasses(layer) {
		if classZoom(cfg, layer, c) != defaultClassZoom(layer, c) {
			n++
		}
	}
	return n
}

// layerChanged reports whether a layer's own settings (on or off, and its
// starting zoom) differ from the defaults.
func layerChanged(cfg *config.Config, layer string) bool {
	def := config.Default().Layers[layer]
	cur, ok := cfg.Layers[layer]
	return ok && (cur.Enabled != def.Enabled || cur.MinZoom != def.MinZoom || cur.ByArea != def.ByArea)
}

// layerRow is a layer's line on the first screen.
func layerRow(cfg *config.Config, layer string) string {
	l := cfg.Layers[layer]
	state := fmt.Sprintf("from z%d", l.MinZoom)
	if !l.Enabled {
		state = "hidden"
	}
	width := len(layer)
	for _, n := range layerNames(cfg) {
		width = max(width, len(n))
	}
	row := fmt.Sprintf("%-*s %-10s %2d classes", width, layer, state, len(layerClasses(layer)))
	if n := changedClasses(cfg, layer); n > 0 {
		row += fmt.Sprintf(", %d changed", n)
	} else if layerChanged(cfg, layer) {
		row += ", changed"
	}
	return row
}

// layersSummary is the one line the main menu shows for the layers.
func layersSummary(cfg *config.Config) string {
	on, changed := 0, 0
	names := layerNames(cfg)
	for _, n := range names {
		if cfg.Layers[n].Enabled {
			on++
		}
		changed += changedClasses(cfg, n)
		if layerChanged(cfg, n) {
			changed++
		}
	}
	s := fmt.Sprintf("%d of %d shown", on, len(names))
	if changed == 0 {
		return s + ", tilemaker's defaults"
	}
	return fmt.Sprintf("%s, %d changed", s, changed)
}

// resetLayer puts a layer back to the defaults.
func resetLayer(cfg *config.Config, layer string) {
	if cfg.Layers == nil {
		cfg.Layers = config.Layers{}
	}
	cfg.Layers[layer] = config.Default().Layers[layer]
}

func resetAllLayers(cfg *config.Config) {
	cfg.Layers = config.Default().Layers
}

// zoomChoices lists what a class can be set to: hidden, then each zoom to max,
// with the default marked. The current value is always among them.
func zoomChoices(cur, def config.Zoom, maxZoom int) []choiceZoom {
	var out []choiceZoom
	add := func(z config.Zoom) {
		label := zoomText(z)
		if z == def {
			label += "   (tilemaker default)"
		}
		out = append(out, choiceZoom{label, z})
	}
	add(config.Zoom{Off: true})
	have := cur.Off
	for z := 0; z <= maxZoom; z++ {
		zz := config.Zoom{Zoom: z}
		add(zz)
		if zz == cur {
			have = true
		}
	}
	if !have {
		add(cur)
	}
	return out
}

type choiceZoom struct {
	label string
	zoom  config.Zoom
}

// editLayers is the first screen: pick a layer, or reset everything.
func editLayers(cfg *config.Config) error {
	const resetKey, backKey = "__reset", "__back"
	for {
		names := layerNames(cfg)
		opts := make([]huh.Option[string], 0, len(names)+2)
		for _, n := range names {
			opts = append(opts, huh.NewOption(layerRow(cfg, n), n))
		}
		opts = append(opts,
			huh.NewOption("Reset every layer to tilemaker's defaults", resetKey),
			huh.NewOption("Back", backKey))
		var pick string
		if err := huh.NewSelect[string]().Title("Layers: choose one to see what shows at which zoom").Options(opts...).Value(&pick).Run(); err != nil {
			return err
		}
		switch pick {
		case backKey:
			return nil
		case resetKey:
			resetAllLayers(cfg)
		default:
			if err := editLayer(cfg, pick); err != nil {
				return err
			}
		}
	}
}

// editLayer is the second screen: one layer's switch, its starting zoom, and
// each of its classes.
func editLayer(cfg *config.Config, layer string) error {
	const (
		shownKey = "__shown"
		startKey = "__start"
		areaKey  = "__area"
		resetKey = "__reset"
		backKey  = "__back"
		prefix   = "class:"
	)
	for {
		l := cfg.Layers[layer]
		classes := layerClasses(layer)
		opts := []huh.Option[string]{
			huh.NewOption(fmt.Sprintf("%-26s %s", "Layer shown", yesNo(l.Enabled)), shownKey),
			huh.NewOption(fmt.Sprintf("%-26s z%d", "Layer starts at zoom", l.MinZoom), startKey),
		}
		if config.HasAreaRule(layer) {
			opts = append(opts, huh.NewOption(fmt.Sprintf("%-26s %s", "Appears by area", areaText(l.ByArea)), areaKey))
		}
		for _, c := range classes {
			opts = append(opts, huh.NewOption(fmt.Sprintf("  %-24s %s", c, classText(cfg, layer, c)), prefix+c))
		}
		opts = append(opts,
			huh.NewOption("Reset this layer to tilemaker's defaults", resetKey),
			huh.NewOption("Back", backKey))

		var pick string
		title := fmt.Sprintf("%s (a class cannot start before the layer does)", layer)
		if err := huh.NewSelect[string]().Title(title).Options(opts...).Value(&pick).Run(); err != nil {
			return err
		}
		switch {
		case pick == backKey:
			return nil
		case pick == resetKey:
			resetLayer(cfg, layer)
		case pick == shownKey:
			l.Enabled = !l.Enabled
			cfg.Layers[layer] = l
		case pick == areaKey:
			l.ByArea = !l.ByArea
			cfg.Layers[layer] = l
		case pick == startKey:
			v := l.MinZoom
			if err := presetField("Layer starts at zoom", &v, zoomPresets(0, cfg.MaxZoom)).edit(); err != nil {
				return err
			}
			l.MinZoom = v
			cfg.Layers[layer] = l
		case strings.HasPrefix(pick, prefix):
			if err := editClass(cfg, layer, strings.TrimPrefix(pick, prefix)); err != nil {
				return err
			}
		}
	}
}

func editClass(cfg *config.Config, layer, class string) error {
	cur, def := classZoom(cfg, layer, class), defaultClassZoom(layer, class)
	choices := zoomChoices(cur, def, cfg.MaxZoom)
	opts := make([]huh.Option[int], len(choices))
	value := 0
	for i, c := range choices {
		opts[i] = huh.NewOption(c.label, i)
		if c.zoom == cur {
			value = i
		}
	}
	title := fmt.Sprintf("%s / %s: first zoom it appears at", layer, class)
	if err := huh.NewSelect[int]().Title(title).Options(opts...).Value(&value).Run(); err != nil {
		return err
	}
	l := cfg.Layers[layer]
	classes := make(map[string]config.Zoom, len(l.Classes)+1)
	for k, v := range l.Classes {
		classes[k] = v
	}
	classes[class] = choices[value].zoom
	l.Classes = classes
	cfg.Layers[layer] = l
	return nil
}

// areaText explains the area rule's state in a few words.
func areaText(on bool) string {
	if on {
		return "yes (bigger polygons first, like tilemaker)"
	}
	return "no (every polygon from its class's zoom)"
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}
