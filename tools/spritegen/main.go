// Command spritegen builds the MapLibre sprite sheets served at /sprites/.
//
// Each icon is a coloured round badge with a white Maki glyph (CC0, see
// icons/LICENSE.txt). The badge colours match the poi-dot layers in the default
// style, so an icon drawn by MapLibre fully covers the dot the raster renderer
// draws for the same feature.
//
// Run from this directory:
//
//	go run . -out ../../internal/sprites/data
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"log"
	"os"
	"path/filepath"
	"sort"

	"github.com/fogleman/gg"
	"github.com/srwiley/oksvg"
	"github.com/srwiley/rasterx"
)

const (
	badge   = 20 // badge diameter at 1x, in pixels
	padding = 2  // transparent border around each icon in the sheet
	cols    = 8
)

type icon struct {
	id    string // sprite name; matches the POI class in the tiles
	svg   string // Maki file name without extension
	color string
}

var icons = []icon{
	{"restaurant", "restaurant", "#e08a3c"}, {"cafe", "cafe", "#e08a3c"}, {"bar", "bar", "#e08a3c"}, {"fast_food", "fast-food", "#e08a3c"},
	{"shop", "shop", "#4f7fc4"}, {"grocery", "grocery", "#4f7fc4"}, {"clothing_store", "clothing-store", "#4f7fc4"}, {"bank", "bank", "#4f7fc4"}, {"post", "post", "#4f7fc4"},
	{"lodging", "lodging", "#8e6cc4"}, {"campsite", "campsite", "#8e6cc4"},
	{"hospital", "hospital", "#d9534f"}, {"pharmacy", "pharmacy", "#d9534f"}, {"fire_station", "fire-station", "#d9534f"}, {"police", "police", "#d9534f"},
	{"school", "school", "#b08a4a"}, {"college", "college", "#b08a4a"}, {"library", "library", "#b08a4a"}, {"museum", "museum", "#b08a4a"},
	{"park", "park", "#4da06b"}, {"playground", "playground", "#4da06b"}, {"golf", "golf", "#4da06b"}, {"zoo", "zoo", "#4da06b"}, {"stadium", "stadium", "#4da06b"},
	{"bus", "bus", "#3a8fb7"}, {"railway", "rail", "#3a8fb7"}, {"harbor", "harbor", "#3a8fb7"}, {"parking", "parking", "#3a8fb7"}, {"fuel", "fuel", "#3a8fb7"},
	{"attraction", "attraction", "#c0568f"},
	{"marker", "marker", "#8a8f98"}, // fallback for classes without an icon
}

type entry struct {
	Width      int `json:"width"`
	Height     int `json:"height"`
	X          int `json:"x"`
	Y          int `json:"y"`
	PixelRatio int `json:"pixelRatio"`
}

func main() {
	out := flag.String("out", "../../internal/sprites/data", "output directory")
	src := flag.String("icons", "icons", "directory with the Maki SVG files")
	flag.Parse()

	for _, ratio := range []int{1, 2} {
		if err := build(*src, *out, ratio); err != nil {
			log.Fatal(err)
		}
	}
}

func build(srcDir, outDir string, ratio int) error {
	cell := (badge + 2*padding) * ratio
	rows := (len(icons) + cols - 1) / cols
	sheet := image.NewRGBA(image.Rect(0, 0, cols*cell, rows*cell))
	index := map[string]entry{}

	for i, ic := range icons {
		tile, err := render(filepath.Join(srcDir, ic.svg+".svg"), ic.color, badge*ratio)
		if err != nil {
			return fmt.Errorf("%s: %w", ic.id, err)
		}
		x := (i%cols)*cell + padding*ratio
		y := (i/cols)*cell + padding*ratio
		draw.Draw(sheet, image.Rect(x, y, x+badge*ratio, y+badge*ratio), tile, image.Point{}, draw.Src)
		index[ic.id] = entry{Width: badge * ratio, Height: badge * ratio, X: x, Y: y, PixelRatio: ratio}
	}

	suffix := ""
	if ratio > 1 {
		suffix = fmt.Sprintf("@%dx", ratio)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, sheet); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(outDir, "sprite"+suffix+".png"), buf.Bytes(), 0o644); err != nil {
		return err
	}
	// Sorted keys keep the output stable between runs.
	ids := make([]string, 0, len(index))
	for id := range index {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var js bytes.Buffer
	js.WriteString("{\n")
	for i, id := range ids {
		b, _ := json.Marshal(index[id])
		sep := ","
		if i == len(ids)-1 {
			sep = ""
		}
		fmt.Fprintf(&js, "  %q: %s%s\n", id, b, sep)
	}
	js.WriteString("}\n")
	return os.WriteFile(filepath.Join(outDir, "sprite"+suffix+".json"), js.Bytes(), 0o644)
}

// render draws one badge of the given size: a coloured disc with a white ring and
// the glyph in white.
func render(svgPath, hex string, size int) (*image.RGBA, error) {
	dc := gg.NewContext(size, size)
	r := float64(size) / 2
	ring := float64(size) / 14
	dc.SetHexColor("#ffffff")
	dc.DrawCircle(r, r, r-0.5)
	dc.Fill()
	dc.SetHexColor(hex)
	dc.DrawCircle(r, r, r-ring-0.5)
	dc.Fill()

	// Rasterise the glyph in black, then use its alpha as a white mask.
	f, err := os.Open(svgPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	ic, err := oksvg.ReadIconStream(f)
	if err != nil {
		return nil, err
	}
	glyph := float64(size) * 0.62
	off := (float64(size) - glyph) / 2
	ic.SetTarget(off, off, glyph, glyph)
	mask := image.NewRGBA(image.Rect(0, 0, size, size))
	ic.Draw(rasterx.NewDasher(size, size, rasterx.NewScannerGV(size, size, mask, mask.Bounds())), 1)

	out := image.NewRGBA(image.Rect(0, 0, size, size))
	draw.Draw(out, out.Bounds(), dc.Image(), image.Point{}, draw.Src)
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			a := mask.RGBAAt(x, y).A
			if a == 0 {
				continue
			}
			white := color.RGBA{255, 255, 255, 255}
			draw.Draw(out, image.Rect(x, y, x+1, y+1), &image.Uniform{color.RGBA{white.R, white.G, white.B, a}}, image.Point{}, draw.Over)
		}
	}
	return out, nil
}
