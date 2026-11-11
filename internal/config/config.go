package config

import (
	"errors"
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// Layer controls one output layer of the conversion.
type Layer struct {
	Enabled bool `yaml:"enabled"`
	MinZoom int  `yaml:"min_zoom"`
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
	Output        string           `yaml:"output"`
	OnConflict    string           `yaml:"on_conflict"`
	Name          string           `yaml:"name"`
	Attribution   string           `yaml:"attribution"`
	MinZoom       int              `yaml:"min_zoom"`
	MaxZoom       int              `yaml:"max_zoom"`
	Workers       int              `yaml:"workers"`
	BatchSize     int              `yaml:"batch_size"`
	MemoryLimitGB int              `yaml:"memory_limit_gb"`
	TempDir       string           `yaml:"temp_dir"`
	Layers        map[string]Layer `yaml:"layers"`
	Modify        []Rule           `yaml:"modify"`
}

// Default returns the built-in configuration.
func Default() Config {
	return Config{
		Output:        DefaultOutput,
		Name:          "MapMyGo",
		Attribution:   "© OpenStreetMap contributors",
		MinZoom:       0,
		MaxZoom:       14,
		Workers:       0,
		MemoryLimitGB: 8,
		BatchSize:     5000,
		Layers: map[string]Layer{
			"transportation":  {Enabled: true, MinZoom: 4},
			"waterway":        {Enabled: true, MinZoom: 8},
			"building":        {Enabled: true, MinZoom: 13},
			"place":           {Enabled: true, MinZoom: 2},
			"boundary":        {Enabled: true, MinZoom: 0},
			"landuse":         {Enabled: true, MinZoom: 6},
			"park":            {Enabled: true, MinZoom: 6},
			"landcover":       {Enabled: true, MinZoom: 6},
			"water":           {Enabled: true, MinZoom: 0},
			"poi":             {Enabled: true, MinZoom: 12},
			"housenumber":     {Enabled: true, MinZoom: 14},
			"aeroway":         {Enabled: true, MinZoom: 11},
			"aerodrome_label": {Enabled: true, MinZoom: 10},
			"mountain_peak":   {Enabled: true, MinZoom: 8},
		},
	}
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
	switch c.OnConflict {
	case "", "replace", "merge", "skip":
	default:
		errs = append(errs, fmt.Errorf("on_conflict %q: want replace, merge, or skip", c.OnConflict))
	}
	return errors.Join(errs...)
}

// DefaultOutput is the file `create` writes when --output is not given.
const DefaultOutput = "mmg-generated.mbtiles"
