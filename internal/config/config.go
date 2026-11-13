package config

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"mapmygo/internal/classify"
)

// Zoom is when one kind of feature first appears: a zoom level, or Off to leave
// it out of the tiles. In YAML it is a number or the word off.
type Zoom struct {
	Off  bool
	Zoom int
}

// String is how a zoom is written: the number, or off.
func (z Zoom) String() string {
	if z.Off {
		return "off"
	}
	return strconv.Itoa(z.Zoom)
}

func (z Zoom) MarshalYAML() (any, error) {
	if z.Off {
		// A node, because a plain string "off" would be quoted: older YAML parsers
		// read it as a boolean. The word is meant to be written as is.
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "off"}, nil
	}
	return z.Zoom, nil
}

func (z *Zoom) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.ScalarNode {
		return fmt.Errorf("line %d: a zoom is a number or the word off", n.Line)
	}
	switch strings.ToLower(n.Value) {
	case "off", "false", "no", "hidden", "none":
		*z = Zoom{Off: true}
		return nil
	}
	v, err := strconv.Atoi(n.Value)
	if err != nil || v < 0 || v > 30 {
		return fmt.Errorf("line %d: %q is not a zoom from 0 to 30 or off", n.Line, n.Value)
	}
	*z = Zoom{Zoom: v}
	return nil
}

// Layer controls one output layer of the conversion. Classes sets, for each kind
// of feature in the layer, the zoom it first appears at; the key is the kind's
// name (classify.Kind.Name), usually the OSM value, such as motorway_link. A
// layer's MinZoom raises every class in it that would start earlier.
//
// ByArea turns tilemaker's area rule on or off for the layers that have it
// (building, water, landcover, landuse): with it on, a polygon appears at the
// zoom its size gives it, never earlier than its class, so a lake shows from zoom
// 6 and a shed only at zoom 14. With it off, every polygon of a class appears at
// the class's zoom, which puts every shed and pond in the tiles from then on.
type Layer struct {
	Enabled bool            `yaml:"enabled"`
	MinZoom int             `yaml:"min_zoom"`
	ByArea  bool            `yaml:"by_area,omitempty"`
	Classes map[string]Zoom `yaml:"classes,omitempty"`
}

// HasAreaRule reports whether any kind in the layer has the area rule, which is
// what makes by_area mean something for it.
func HasAreaRule(layer string) bool {
	for _, k := range classify.Kinds {
		if k.Layer == layer && k.Area != classify.NoArea {
			return true
		}
	}
	return false
}

// Layers maps layer names to their settings. Reading a file merges it over the
// settings already in the map, which are the defaults: a layer or class that the
// file does not mention keeps its default, and so does a setting it leaves out.
type Layers map[string]Layer

// rawLayer is a layer as written in a file, where every setting is optional.
type rawLayer struct {
	Enabled *bool           `yaml:"enabled"`
	MinZoom *int            `yaml:"min_zoom"`
	ByArea  *bool           `yaml:"by_area"`
	Classes map[string]Zoom `yaml:"classes"`
}

func (ls *Layers) UnmarshalYAML(n *yaml.Node) error {
	var raw map[string]rawLayer
	if err := n.Decode(&raw); err != nil {
		return err
	}
	if *ls == nil {
		*ls = Layers{}
	}
	// Report problems in file order, so the first one a person sees is the first
	// one in the file.
	for i := 0; i+1 < len(n.Content); i += 2 {
		name := n.Content[i].Value
		def, ok := (*ls)[name]
		if !ok {
			return fmt.Errorf("line %d: unknown layer %q (layers: %s)", n.Content[i].Line, name, strings.Join(ls.names(), ", "))
		}
		r := raw[name]
		if r.Enabled != nil {
			def.Enabled = *r.Enabled
		}
		if r.MinZoom != nil {
			def.MinZoom = *r.MinZoom
		}
		if r.ByArea != nil {
			if !HasAreaRule(name) {
				return fmt.Errorf("line %d: by_area has no meaning for layer %s: only %s have the area rule", n.Content[i].Line, name, strings.Join(areaLayers(), ", "))
			}
			def.ByArea = *r.ByArea
		}
		// Copy the classes so the defaults the caller still holds are not changed.
		classes := make(map[string]Zoom, len(def.Classes))
		for k, v := range def.Classes {
			classes[k] = v
		}
		body := n.Content[i+1]
		for j := 0; j+1 < len(body.Content); j += 2 {
			if body.Content[j].Value != "classes" {
				continue
			}
			cn := body.Content[j+1]
			for k := 0; k+1 < len(cn.Content); k += 2 {
				cls := cn.Content[k].Value
				if _, ok := classes[cls]; !ok {
					return fmt.Errorf("line %d: layer %s has no class %q (classes: %s)", cn.Content[k].Line, name, cls, strings.Join(sortedKeys(classes), ", "))
				}
				classes[cls] = r.Classes[cls]
			}
		}
		def.Classes = classes
		(*ls)[name] = def
	}
	return nil
}

func (ls Layers) names() []string { return sortedKeys(ls) }

// fileLayer is a layer as written to a file. by_area is written for every layer
// that has the area rule, off as well as on, and for no other: a plain omitempty
// would drop an "off" and the next load would turn it back on.
type fileLayer struct {
	Enabled bool            `yaml:"enabled"`
	MinZoom int             `yaml:"min_zoom"`
	ByArea  *bool           `yaml:"by_area,omitempty"`
	Classes map[string]Zoom `yaml:"classes,omitempty"`
}

func (ls Layers) MarshalYAML() (any, error) {
	out := make(map[string]fileLayer, len(ls))
	for name, l := range ls {
		f := fileLayer{Enabled: l.Enabled, MinZoom: l.MinZoom, Classes: l.Classes}
		if HasAreaRule(name) {
			by := l.ByArea
			f.ByArea = &by
		}
		out[name] = f
	}
	return out, nil
}

// areaLayers lists the layers that have the area rule, in table order.
func areaLayers() []string {
	var out []string
	seen := map[string]bool{}
	for _, k := range classify.Kinds {
		if k.Area != classify.NoArea && !seen[k.Layer] {
			seen[k.Layer] = true
			out = append(out, k.Layer)
		}
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Rule removes features from an existing MBTiles file (used by `modify`).
// Where uses the Mapbox filter syntax; Zoom is an inclusive [min, max] range.
type Rule struct {
	Layer  string `yaml:"layer"`
	Where  any    `yaml:"where,omitempty"`
	Zoom   []int  `yaml:"zoom,omitempty"`
	Action string `yaml:"action"`
}

// Config holds every setting for create, add, and modify.
type Config struct {
	Output        string `yaml:"output"`
	OnConflict    string `yaml:"on_conflict"`
	Name          string `yaml:"name"`
	Attribution   string `yaml:"attribution"`
	MinZoom       int    `yaml:"min_zoom"`
	MaxZoom       int    `yaml:"max_zoom"`
	Workers       int    `yaml:"workers"`
	BatchSize     int    `yaml:"batch_size"`
	MemoryLimitGB int    `yaml:"memory_limit_gb"`
	TempDir       string `yaml:"temp_dir"`
	Layers        Layers `yaml:"layers"`
	Modify        []Rule `yaml:"modify"`
}

// layerMinZoom is the zoom each layer starts at: tilemaker's `minzoom` for the
// layer. Individual classes can start later; they cannot start earlier.
var layerMinZoom = map[string]int{
	"transportation":      4,
	"transportation_name": 8,
	"water_name":          14,
	"waterway":            8,
	"building":            13,
	"place":               0,
	"boundary":            0,
	"landuse":             4,
	"park":                11,
	"landcover":           0,
	"water":               0, // tilemaker starts water at 6 but writes ocean from 0; the classes carry the 6
	"poi":                 12,
	"housenumber":         14,
	"aeroway":             11,
	"aerodrome_label":     10,
	"mountain_peak":       11,
}

// Default returns the built-in configuration. The zoom of every class is
// tilemaker's, from classify.Kinds.
func Default() Config {
	layers := Layers{}
	for name, z := range layerMinZoom {
		layers[name] = Layer{Enabled: true, MinZoom: z, Classes: map[string]Zoom{}}
	}
	for _, k := range classify.Kinds {
		l, ok := layers[k.Layer]
		if !ok { // a layer the table has that layerMinZoom does not name: show it from zoom 0
			l = Layer{Enabled: true, Classes: map[string]Zoom{}}
		}
		l.Classes[k.Name()] = Zoom{Zoom: k.MinZoom}
		if k.Area != classify.NoArea {
			l.ByArea = true
		}
		layers[k.Layer] = l
	}
	return Config{
		Output:        DefaultOutput,
		Name:          "MapMyGo",
		Attribution:   "© OpenStreetMap contributors",
		MinZoom:       0,
		MaxZoom:       14,
		Workers:       0,
		MemoryLimitGB: 8,
		BatchSize:     5000,
		Layers:        layers,
	}
}

// AreaRule returns the area rule in force for a kind: its own rule when its
// layer has by_area on, none when it is off. A layer the configuration does not
// mention keeps the kind's rule.
func (c Config) AreaRule(k classify.Kind) classify.AreaRule {
	if l, ok := c.Layers[k.Layer]; ok && !l.ByArea {
		return classify.NoArea
	}
	return k.Area
}

// LayerFloor returns the zoom a kind's layer starts at: nothing in the layer
// appears before it.
func (c Config) LayerFloor(k classify.Kind) int {
	if l, ok := c.Layers[k.Layer]; ok {
		return l.MinZoom
	}
	return 0
}

// ClassZoom returns the zoom a kind of feature starts at under this
// configuration, and whether it is in the tiles at all: a hidden class or layer
// is not. The layer's own minimum zoom raises a class that would start earlier.
func (c Config) ClassZoom(k classify.Kind) (zoom int, shown bool) {
	l, ok := c.Layers[k.Layer]
	if !ok {
		return k.MinZoom, true
	}
	if !l.Enabled {
		return 0, false
	}
	z := Zoom{Zoom: k.MinZoom}
	if set, has := l.Classes[k.Name()]; has {
		z = set
	}
	if z.Off {
		return 0, false
	}
	return max(z.Zoom, l.MinZoom), true
}

// Load reads a YAML file over the defaults. Keys missing from the file keep
// their default values.
func Load(path string) (Config, error) {
	cfg := Default()
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, err
	}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

const header = "# MapMyGo configuration. Values shown are the defaults.\n# Flags override this file; the interactive menu overrides both.\n\n"

// Save writes the configuration as YAML.
func Save(path string, cfg Config) error {
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	return os.WriteFile(path, append([]byte(header), data...), 0o644)
}

// Validate checks the settings that every command depends on.
func (c Config) Validate() error {
	var errs []error
	if c.MinZoom < 0 || c.MaxZoom > 30 || c.MinZoom > c.MaxZoom {
		errs = append(errs, fmt.Errorf("zoom range %d-%d is invalid (0-30, min <= max)", c.MinZoom, c.MaxZoom))
	}
	if c.BatchSize < 1 {
		errs = append(errs, errors.New("batch_size must be at least 1"))
	}
	if c.Workers < 0 {
		errs = append(errs, errors.New("workers cannot be negative"))
	}
	if c.MemoryLimitGB < 0 {
		errs = append(errs, errors.New("memory_limit_gb cannot be negative"))
	}
	for _, name := range c.Layers.names() {
		l := c.Layers[name]
		if l.MinZoom < 0 || l.MinZoom > 30 {
			errs = append(errs, fmt.Errorf("layer %s: min_zoom %d is not from 0 to 30", name, l.MinZoom))
		}
		for cls, z := range l.Classes {
			if !z.Off && (z.Zoom < 0 || z.Zoom > 30) {
				errs = append(errs, fmt.Errorf("layer %s, class %s: zoom %d is not from 0 to 30", name, cls, z.Zoom))
			}
		}
	}
	switch c.OnConflict {
	case "", "replace", "merge", "skip":
	default:
		errs = append(errs, fmt.Errorf("on_conflict %q: want replace, merge, or skip", c.OnConflict))
	}
	return errors.Join(errs...)
}

// DefaultOutput is the file `create` writes when --output is not given.
const DefaultOutput = "mmg-generated.mbtiles"
