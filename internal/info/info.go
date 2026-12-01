// Package info describes what is inside a file given to mapmygo: an OSM PBF
// extract, ocean polygons, an MBTiles or PMTiles file, or GeoJSON. It reads as
// little as it can; the all option adds the details that need a pass over the
// whole file.
package info

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"mapmygo/internal/inputs"
)

// Run writes a description of the file at path to w. With all, it also reads the
// whole file for details such as element counts and layers, which can take a
// while on large files.
func Run(w io.Writer, path string, all bool) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if st.IsDir() {
		return fmt.Errorf("%s is a directory; info takes a file", path)
	}
	r := &report{w: w}
	r.kv("File", "%s", path)
	r.kv("Size", "%s (%s bytes)", humanBytes(st.Size()), commas(st.Size()))

	kind, err := inputs.Detect(path)
	switch {
	case errors.Is(err, inputs.ErrUnrecognised):
		return genericInfo(r, path, st, all)
	case err != nil:
		return err
	}
	switch kind {
	case inputs.MBTiles:
		return mbtilesInfo(r, path, all)
	case inputs.PMTiles:
		return pmtilesInfo(r, path, all)
	case inputs.PBF:
		return pbfInfo(r, path, all)
	case inputs.Shapefile:
		return shapefileInfo(r, path, all)
	case inputs.GeoJSON:
		return geojsonInfo(r, path, all)
	}
	return fmt.Errorf("%s: no description for %s files", path, kind)
}

// report writes aligned "Key: value" lines in sections.
type report struct{ w io.Writer }

const keyWidth = 18

func (r *report) kv(key string, format string, args ...any) {
	fmt.Fprintf(r.w, "%-*s %s\n", keyWidth, key+":", fmt.Sprintf(format, args...))
}

// section starts a titled group of lines.
func (r *report) section(title string) {
	fmt.Fprintf(r.w, "\n%s\n", title)
}

// line writes an indented line within a section.
func (r *report) line(format string, args ...any) {
	fmt.Fprintf(r.w, "  %s\n", fmt.Sprintf(format, args...))
}

func humanBytes(n int64) string {
	const unit = 1000
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "kMGTPE"[exp])
}

// commas formats n with thousands separators.
func commas(n int64) string {
	s := fmt.Sprint(n)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// truncate shortens s to at most n runes, for one-line display.
func truncate(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func bounds(b [4]float64) string {
	return fmt.Sprintf("%.5f, %.5f, %.5f, %.5f (west, south, east, north)", b[0], b[1], b[2], b[3])
}
