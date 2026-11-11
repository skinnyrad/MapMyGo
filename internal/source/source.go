package source

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

var ErrNotFound = errors.New("tile not found")

var (
	sqliteMagic  = []byte("SQLite format 3\x00")
	pmtilesMagic = []byte("PMTiles")
)

type Format string

const (
	FormatPNG  Format = "png"
	FormatJPG  Format = "jpg"
	FormatWebP Format = "webp"
	FormatPBF  Format = "pbf"
)

func parseFormat(s string) (Format, error) {
	f := Format(strings.ToLower(s))
	switch f {
	case FormatPNG, FormatJPG, FormatWebP, FormatPBF:
		return f, nil
	}
	return "", fmt.Errorf("unsupported tile format %q", s)
}

func (f Format) IsVector() bool {
	return f == FormatPBF
}

func (f Format) ContentType() string {
	switch f {
	case FormatPNG:
		return "image/png"
	case FormatJPG:
		return "image/jpeg"
	case FormatWebP:
		return "image/webp"
	case FormatPBF:
		return "application/vnd.mapbox-vector-tile"
	}
	return "application/octet-stream"
}

type Encoding int

const (
	EncodingNone Encoding = iota
	EncodingGzip
)

func Decompress(data []byte, enc Encoding) ([]byte, error) {
	if enc != EncodingGzip {
		return data, nil
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("gzip: %w", err)
	}
	defer zr.Close()
	return io.ReadAll(zr)
}

func detectEncoding(data []byte) Encoding {
	if len(data) >= 2 && data[0] == 0x1f && data[1] == 0x8b {
		return EncodingGzip
	}
	return EncodingNone
}

type Metadata struct {
	Name         string
	Format       Format
	Bounds       [4]float64
	MinZoom      int
	MaxZoom      int
	Attribution  string
	VectorLayers []string
}

type TileSource interface {
	Metadata() Metadata
	Get(z, x, y int) ([]byte, Encoding, error)
	Close() error
}

// Kind reports the tile container type of path: "mbtiles" or "pmtiles".
// It reads the file header, not the extension.
func Kind(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	head := make([]byte, 16)
	n, _ := io.ReadFull(f, head)
	head = head[:n]

	switch {
	case bytes.HasPrefix(head, sqliteMagic):
		return "mbtiles", nil
	case bytes.HasPrefix(head, pmtilesMagic):
		return "pmtiles", nil
	}
	return "", fmt.Errorf("%s: not an MBTiles or PMTiles file", path)
}

func Open(path string) (TileSource, error) {
	kind, err := Kind(path)
	if err != nil {
		return nil, err
	}
	if kind == "mbtiles" {
		return openMBTiles(path)
	}
	return openPMTiles(path)
}

func parseBounds(s string) ([4]float64, error) {
	var b [4]float64
	parts := strings.Split(s, ",")
	if len(parts) != 4 {
		return b, fmt.Errorf("bounds %q: want 4 values", s)
	}
	for i, p := range parts {
		v, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
		if err != nil {
			return b, fmt.Errorf("bounds %q: %w", s, err)
		}
		b[i] = v
	}
	return b, nil
}

type jsonMeta struct {
	Name         string `json:"name"`
	Attribution  string `json:"attribution"`
	VectorLayers []struct {
		ID string `json:"id"`
	} `json:"vector_layers"`
}

func parseJSONMeta(raw []byte) (jsonMeta, error) {
	var m jsonMeta
	if len(bytes.TrimSpace(raw)) == 0 {
		return m, nil
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return m, fmt.Errorf("metadata json: %w", err)
	}
	return m, nil
}

func (m jsonMeta) layerIDs() []string {
	ids := make([]string, 0, len(m.VectorLayers))
	for _, l := range m.VectorLayers {
		ids = append(ids, l.ID)
	}
	return ids
}
