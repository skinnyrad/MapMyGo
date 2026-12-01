package info

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"mapmygo/internal/osm"
)

func pbfInfo(r *report, path string, all bool) error {
	p, err := osm.InspectPBF(path, all)
	if err != nil {
		return err
	}
	r.kv("Type", "OpenStreetMap PBF extract")
	if p.HasBounds {
		r.kv("Bounds", "%s", bounds(p.Bounds))
	} else {
		r.kv("Bounds", "none in the header")
	}
	if p.WritingProgram != "" {
		r.kv("Written by", "%s", p.WritingProgram)
	}
	if p.Source != "" {
		r.kv("Source", "%s", p.Source)
	}
	if p.ReplicationTime != 0 {
		r.kv("Data as of", "%s", time.Unix(p.ReplicationTime, 0).UTC().Format("2006-01-02 15:04:05 UTC"))
	}
	if p.ReplicationSeq != 0 {
		r.kv("Replication seq", "%d", p.ReplicationSeq)
	}
	if p.ReplicationURL != "" {
		r.kv("Replication URL", "%s", p.ReplicationURL)
	}
	if len(p.RequiredFeatures) > 0 {
		r.kv("Required", "%s", strings.Join(p.RequiredFeatures, ", "))
	}
	if len(p.OptionalFeatures) > 0 {
		r.kv("Optional", "%s", strings.Join(p.OptionalFeatures, ", "))
	}
	r.kv("Blocks", "%s data blocks (%s with nodes, %s with ways, %s with relations)",
		commas(int64(p.Blocks)), commas(int64(p.NodeBlocks)), commas(int64(p.WayBlocks)), commas(int64(p.RelationBlocks)))
	if p.Counted {
		r.section("Elements")
		r.line("nodes:     %s", commas(p.Nodes))
		r.line("ways:      %s", commas(p.Ways))
		r.line("relations: %s", commas(p.Relations))
	} else {
		fmt.Fprintln(r.w, "\nUse --all to count the nodes, ways and relations.")
	}
	return nil
}

func shapefileInfo(r *report, path string, all bool) error {
	s, err := osm.InspectShapefile(path, all)
	if err != nil {
		return err
	}
	r.kv("Type", "Shapefile (%s)", s.TypeName)
	r.kv("Contents", "%s", s.Style)
	if strings.EqualFold(filepath.Ext(path), ".zip") || s.Name != filepath.Base(path) {
		r.kv("Shapefile", "%s (%s uncompressed)", s.Name, humanBytes(s.Size))
	}
	r.kv("Bounds", "%s", bounds(s.Bounds))
	r.kv("Coordinates", "%s", s.Projection)
	if s.HasRecords {
		r.kv("Records", "%s", commas(int64(s.Records)))
	} else {
		r.kv("Records", "not counted (no .shx index; use --all)")
	}
	if len(s.Sidecars) > 0 {
		r.kv("Other files", "%s", strings.Join(s.Sidecars, ", "))
	}
	if s.PRJ != "" {
		r.kv("Projection file", "%s", truncate(s.PRJ, 100))
	}
	if s.Detailed {
		types := make([]string, 0, len(s.ByType))
		for t, n := range s.ByType {
			types = append(types, fmt.Sprintf("%s: %s", t, commas(int64(n))))
		}
		sort.Strings(types)
		r.section("Shapes")
		r.line("%s", strings.Join(types, ", "))
		if s.Rings > 0 {
			r.line("polygon rings: %s, points: %s", commas(s.Rings), commas(s.Points))
		}
	}
	return nil
}

// genericInfo describes a file that is not a kind mapmygo reads.
func genericInfo(r *report, path string, st os.FileInfo, all bool) error {
	r.kv("Type", "not a format mapmygo reads (OSM PBF, shapefile, MBTiles, PMTiles, GeoJSON)")
	r.kv("Modified", "%s", st.ModTime().Format("2006-01-02 15:04:05"))
	if ext := filepath.Ext(path); ext != "" {
		r.kv("Extension", "%s", ext)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	head, _ := io.ReadAll(io.LimitReader(f, 4096))
	if len(head) == 0 {
		r.kv("Contents", "empty")
		return nil
	}
	switch {
	case bytes.HasPrefix(head, []byte("PK\x03\x04")):
		r.kv("Looks like", "zip archive")
		zipContents(r, path)
	case bytes.HasPrefix(head, []byte{0x1f, 0x8b}):
		r.kv("Looks like", "gzip-compressed data")
	case bytes.HasPrefix(head, []byte("%PDF")):
		r.kv("Looks like", "PDF document")
	case bytes.HasPrefix(head, []byte("\x89PNG")):
		r.kv("Looks like", "PNG image")
	case isText(head):
		first, _, _ := strings.Cut(string(head), "\n")
		r.kv("Looks like", "text")
		r.kv("First line", "%s", truncate(first, 100))
	default:
		n := min(len(head), 8)
		r.kv("Looks like", "binary data")
		r.kv("First bytes", "% x", head[:n])
	}
	return nil
}

func zipContents(r *report, path string) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return
	}
	defer zr.Close()
	r.section(fmt.Sprintf("Zip contents (%d entries)", len(zr.File)))
	for i, f := range zr.File {
		if i == 20 {
			r.line("... %d more", len(zr.File)-20)
			break
		}
		r.line("%-50s %s", truncate(f.Name, 50), humanBytes(int64(f.UncompressedSize64)))
	}
}

// isText reports whether b looks like UTF-8 text. A multi-byte character cut by
// the end of the sample does not count against it.
func isText(b []byte) bool {
	if bytes.IndexByte(b, 0) >= 0 {
		return false
	}
	for len(b) > 0 {
		c, n := utf8.DecodeRune(b)
		if c == utf8.RuneError && n <= 1 {
			return !utf8.FullRune(b) && len(b) < utf8.UTFMax
		}
		b = b[n:]
	}
	return true
}
