package cli

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/charmbracelet/huh"

	"mapmygo/internal/config"
	"mapmygo/internal/scan"
)

// field is one row in the interactive menu.
type field struct {
	label string
	show  func() string
	edit  func() error
}

// preset is one choice in a selector for a numeric setting.
type preset struct {
	label string
	value int
}

// textField edits free text: names, attribution, and paths.
func textField(label string, p *string) field {
	return field{
		label: label,
		show:  func() string { return *p },
		edit: func() error {
			v := *p
			if err := huh.NewInput().Title(label).Value(&v).Run(); err != nil {
				return err
			}
			*p = strings.TrimSpace(v)
			return nil
		},
	}
}

// presetField edits a numeric setting by choosing from a list. The current
// value is always among the choices, so it can be kept unchanged.
func presetField(label string, p *int, presets []preset) field {
	return field{
		label: label,
		show:  func() string { return presetLabel(presets, *p) },
		edit: func() error {
			opts := make([]huh.Option[int], 0, len(presets)+1)
			found := false
			for _, pr := range presets {
				opts = append(opts, huh.NewOption(pr.label, pr.value))
				if pr.value == *p {
					found = true
				}
			}
			if !found {
				opts = append(opts, huh.NewOption(strconv.Itoa(*p), *p))
			}
			v := *p
			if err := huh.NewSelect[int]().Title(label).Options(opts...).Value(&v).Run(); err != nil {
				return err
			}
			*p = v
			return nil
		},
	}
}

// choiceField edits a text setting that only takes a fixed set of values.
func choiceField(label string, p *string, choices []choice) field {
	return field{
		label: label,
		show: func() string {
			for _, c := range choices {
				if c.value == *p {
					return c.label
				}
			}
			return *p
		},
		edit: func() error {
			v := *p
			opts := make([]huh.Option[string], 0, len(choices))
			for _, c := range choices {
				opts = append(opts, huh.NewOption(c.label, c.value))
			}
			if err := huh.NewSelect[string]().Title(label).Options(opts...).Value(&v).Run(); err != nil {
				return err
			}
			*p = v
			return nil
		},
	}
}

// choice is one option of a text setting with a fixed set of values.
type choice struct {
	label string
	value string
}

var conflictChoices = []choice{
	{"Auto (replace; merge when adding ocean polygons)", ""},
	{"Replace the whole tile", "replace"},
	{"Merge features into the existing tile", "merge"},
	{"Keep the existing tile", "skip"},
}

func presetLabel(presets []preset, v int) string {
	for _, pr := range presets {
		if pr.value == v {
			return pr.label
		}
	}
	return strconv.Itoa(v)
}

func zoomPresets(min, max int) []preset {
	var out []preset
	for z := min; z <= max; z++ {
		out = append(out, preset{label: strconv.Itoa(z), value: z})
	}
	return out
}

var (
	workerPresets = []preset{
		{"Auto (one per CPU)", 0}, {"1", 1}, {"2", 2}, {"4", 4}, {"8", 8}, {"12", 12}, {"16", 16}, {"32", 32},
	}
	batchPresets = []preset{
		{"1000", 1000}, {"2500", 2500}, {"5000", 5000}, {"10000", 10000}, {"25000", 25000}, {"50000", 50000},
	}
	memoryPresets = []preset{
		{"No limit", 0}, {"1 GB", 1024}, {"2 GB", 2048}, {"4 GB", 4096}, {"8 GB", 8192}, {"16 GB", 16384}, {"32 GB", 32768},
	}
)

// fieldFor returns the menu row for a named setting. Settings with a fixed set
// of values use presets; only free text uses a text input.
func fieldFor(cfg *config.Config, name string) (field, bool) {
	switch name {
	case "output":
		return textField("Output MBTiles file", &cfg.Output), true
	case "name":
		return textField("Tileset name", &cfg.Name), true
	case "attribution":
		return textField("Attribution", &cfg.Attribution), true
	case "min_zoom":
		return presetField("Minimum zoom", &cfg.MinZoom, zoomPresets(0, 30)), true
	case "max_zoom":
		return presetField("Maximum zoom", &cfg.MaxZoom, zoomPresets(0, 30)), true
	case "workers":
		return presetField("Worker threads", &cfg.Workers, workerPresets), true
	case "batch_size":
		return presetField("Tiles per database transaction", &cfg.BatchSize, batchPresets), true
	case "on_conflict":
		return choiceField("When a tile already exists", &cfg.OnConflict, conflictChoices), true
	case "memory_limit":
		return presetField("Memory limit for node index", &cfg.MemoryLimitMB, memoryPresets), true
	case "layers":
		return field{
			label: "Layers",
			show: func() string {
				on := 0
				for _, l := range cfg.Layers {
					if l.Enabled {
						on++
					}
				}
				return fmt.Sprintf("%d of %d enabled", on, len(cfg.Layers))
			},
			edit: func() error { return editLayers(cfg) },
		}, true
	}
	return field{}, false
}

// runMenu shows the extra rows, then the named settings, then Run and Quit.
// It returns true when the user chooses Run. Ctrl-C returns an error.
// schema may be nil for commands that do not work on a tile file.
func runMenu(title string, cfg *config.Config, schema *scan.Schema, extra []field, names ...string) (bool, error) {
	fields := append([]field{}, extra...)
	for _, n := range names {
		if n == "rules" {
			fields = append(fields, rulesField(cfg, schema))
			continue
		}
		if f, ok := fieldFor(cfg, n); ok {
			fields = append(fields, f)
		}
	}
	const runKey, quitKey = "__run", "__quit"

	for {
		opts := make([]huh.Option[string], 0, len(fields)+2)
		for i, f := range fields {
			opts = append(opts, huh.NewOption(fmt.Sprintf("%-36s %s", f.label, f.show()), fmt.Sprint(i)))
		}
		opts = append(opts,
			huh.NewOption("Run", runKey),
			huh.NewOption("Quit", quitKey),
		)

		var choice string
		if err := huh.NewSelect[string]().Title(title).Options(opts...).Value(&choice).Run(); err != nil {
			return false, err
		}
		switch choice {
		case runKey:
			return true, nil
		case quitKey:
			return false, nil
		}
		var idx int
		fmt.Sscan(choice, &idx)
		if err := fields[idx].edit(); err != nil {
			return false, err
		}
	}
}

// askSave asks whether to save the configuration to a YAML file. The default is No.
func askSave(cfg config.Config) error {
	var save bool
	if err := huh.NewConfirm().Title("Save this configuration to a YAML file?").Affirmative("Yes").Negative("No").Value(&save).Run(); err != nil {
		return err
	}
	if !save {
		return nil
	}
	path := "mapmygo.yaml"
	if err := huh.NewInput().Title("File path").Value(&path).Run(); err != nil {
		return err
	}
	if err := config.Save(path, cfg); err != nil {
		return err
	}
	fmt.Println("saved", path)
	return nil
}

func editLayers(cfg *config.Config) error {
	names := sortedLayers(cfg)
	var chosen []string
	var opts []huh.Option[string]
	for _, n := range names {
		opt := huh.NewOption(n, n)
		if cfg.Layers[n].Enabled {
			opt = opt.Selected(true)
			chosen = append(chosen, n)
		}
		opts = append(opts, opt)
	}
	if err := huh.NewMultiSelect[string]().Title("Enabled layers").Options(opts...).Value(&chosen).Run(); err != nil {
		return err
	}
	on := map[string]bool{}
	for _, n := range chosen {
		on[n] = true
	}
	for _, n := range names {
		l := cfg.Layers[n]
		l.Enabled = on[n]
		cfg.Layers[n] = l
	}
	return nil
}

func sortedLayers(cfg *config.Config) []string {
	names := make([]string, 0, len(cfg.Layers))
	for n := range cfg.Layers {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}
