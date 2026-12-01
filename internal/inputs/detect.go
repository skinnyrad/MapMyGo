// Package inputs identifies the files given on the command line by their contents.
package inputs

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// Kind is the detected type of an input file.
type Kind string

const (
	PBF       Kind = "pbf"       // OpenStreetMap extract (.osm.pbf)
	Shapefile Kind = "shapefile" // ocean/water polygons, as .shp or a zip containing one
	MBTiles   Kind = "mbtiles"
	PMTiles   Kind = "pmtiles"
	GeoJSON   Kind = "geojson" // recognised so it can be described; not read as an input
)

// ErrUnrecognised is wrapped by the error Detect returns for a file that is
// not any known kind, as opposed to one that cannot be read.
var ErrUnrecognised = errors.New("unrecognised file")

const maxHeaderBlob = 64 * 1024

// Detect reads the start of path and returns its kind. It returns an error
// for files it does not recognise.
func Detect(path string) (Kind, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	head := make([]byte, 16)
	n, _ := io.ReadFull(f, head)
	head = head[:n]

	switch {
	case isPrefix(head, "SQLite format 3\x00"):
		return MBTiles, nil
	case isPrefix(head, "PMTiles"):
		return PMTiles, nil
	case isPrefix(head, "PK\x03\x04"):
		if hasShapefile(path) {
			return Shapefile, nil
		}
		return "", fmt.Errorf("%s: zip file does not contain a shapefile: %w", path, ErrUnrecognised)
	case len(head) >= 4 && binary.BigEndian.Uint32(head) == 9994:
		return Shapefile, nil
	}

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	if isPBF(f) {
		return PBF, nil
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	if isGeoJSON(f) {
		return GeoJSON, nil
	}
	return "", fmt.Errorf("%s: unrecognised file (expected an .osm.pbf, a shapefile or zip of one, an MBTiles file, or a PMTiles file): %w", path, ErrUnrecognised)
}

// Require checks that path is one of the wanted kinds and returns its kind.
func Require(path string, want ...Kind) (Kind, error) {
	k, err := Detect(path)
	if err != nil {
		return "", err
	}
	for _, w := range want {
		if k == w {
			return k, nil
		}
	}
	return "", fmt.Errorf("%s is %s, which is not allowed here", path, k)
}

func isPrefix(b []byte, s string) bool {
	return len(b) >= len(s) && string(b[:len(s)]) == s
}

// isPBF checks the first blob of an OSM PBF file. Its BlobHeader type is "OSMHeader".
func isPBF(r io.Reader) bool {
	var lenBuf [4]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return false
	}
	n := binary.BigEndian.Uint32(lenBuf[:])
	if n == 0 || n > maxHeaderBlob {
		return false
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return false
	}
	// BlobHeader field 1 (type, a string): tag 0x0a, length, bytes.
	if len(buf) < 2 || buf[0] != 0x0a {
		return false
	}
	l := int(buf[1])
	if l > len(buf)-2 {
		return false
	}
	return string(buf[2:2+l]) == "OSMHeader"
}

func hasShapefile(path string) bool {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return false
	}
	defer zr.Close()
	for _, f := range zr.File {
		if strings.EqualFold(f.Name[strings.LastIndex(f.Name, ".")+1:], "shp") {
			return true
		}
	}
	return false
}

// isGeoJSON checks that the start of r is a JSON object that looks like GeoJSON.
func isGeoJSON(r io.Reader) bool {
	buf, _ := io.ReadAll(io.LimitReader(r, 64*1024))
	buf = bytes.TrimPrefix(buf, []byte("\xef\xbb\xbf"))
	buf = bytes.TrimLeft(buf, " \t\r\n")
	if len(buf) == 0 || buf[0] != '{' || !bytes.Contains(buf, []byte(`"type"`)) {
		return false
	}
	for _, w := range []string{"FeatureCollection", `"Feature"`, "GeometryCollection", `"coordinates"`} {
		if bytes.Contains(buf, []byte(w)) {
			return true
		}
	}
	return false
}
