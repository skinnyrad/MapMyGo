package source

import (
	"encoding/binary"
	"fmt"
	"os"
)

// PMTilesInfo is the header of a PMTiles file and its metadata JSON.
type PMTilesInfo struct {
	Version             int
	RootLength          uint64
	MetadataLength      uint64
	LeafLength          uint64
	DataLength          uint64
	AddressedTiles      uint64 // tiles addressed, counting repeats
	TileEntries         uint64 // directory entries
	TileContents        uint64 // distinct tile blobs
	Clustered           bool
	InternalCompression string
	TileCompression     string
	TileType            string
	MinZoom, MaxZoom    int
	Bounds              [4]float64 // west, south, east, north
	CenterZoom          int
	Center              [2]float64 // longitude, latitude
	MetadataJSON        []byte     // nil when it could not be read
	MetadataErr         error
}

var pmCompressionNames = map[uint8]string{0: "unknown", 1: "none", 2: "gzip", 3: "brotli", 4: "zstd"}
var pmTypeNames = map[uint8]string{0: "unknown", 1: "mvt (vector)", 2: "png", 3: "jpeg", 4: "webp", 5: "avif"}

// ReadPMTilesInfo reads only the header and metadata of a PMTiles file; it does
// not need the file to be one that mapmygo can serve.
func ReadPMTilesInfo(path string) (PMTilesInfo, error) {
	var info PMTilesInfo
	f, err := os.Open(path)
	if err != nil {
		return info, err
	}
	defer f.Close()
	b := make([]byte, pmtilesHeaderLen)
	if _, err := f.ReadAt(b, 0); err != nil {
		return info, fmt.Errorf("%s: %w", path, err)
	}
	if string(b[:7]) != string(pmtilesMagic) {
		return info, fmt.Errorf("%s: not a PMTiles file", path)
	}
	le := binary.LittleEndian
	name := func(m map[uint8]string, v uint8) string {
		if n, ok := m[v]; ok {
			return n
		}
		return fmt.Sprintf("code %d", v)
	}
	info = PMTilesInfo{
		Version:             int(b[7]),
		RootLength:          le.Uint64(b[16:]),
		MetadataLength:      le.Uint64(b[32:]),
		LeafLength:          le.Uint64(b[48:]),
		DataLength:          le.Uint64(b[64:]),
		AddressedTiles:      le.Uint64(b[72:]),
		TileEntries:         le.Uint64(b[80:]),
		TileContents:        le.Uint64(b[88:]),
		Clustered:           b[96] == 1,
		InternalCompression: name(pmCompressionNames, b[97]),
		TileCompression:     name(pmCompressionNames, b[98]),
		TileType:            name(pmTypeNames, b[99]),
		MinZoom:             int(b[100]),
		MaxZoom:             int(b[101]),
		CenterZoom:          int(b[118]),
	}
	for i := range info.Bounds {
		info.Bounds[i] = e7(int32(le.Uint32(b[102+4*i:])))
	}
	info.Center = [2]float64{e7(int32(le.Uint32(b[119:]))), e7(int32(le.Uint32(b[123:])))}

	if info.Version != pmtilesVersion {
		info.MetadataErr = fmt.Errorf("PMTiles version %d: only version %d metadata can be read", info.Version, pmtilesVersion)
		return info, nil
	}
	meta, err := (&PMTiles{f: f}).readAt(le.Uint64(b[24:]), info.MetadataLength)
	if err == nil {
		switch b[97] {
		case 1:
		case 2:
			meta, err = Decompress(meta, EncodingGzip)
		default:
			err = fmt.Errorf("metadata is %s-compressed", info.InternalCompression)
		}
	}
	if err != nil {
		info.MetadataErr = err
		return info, nil
	}
	info.MetadataJSON = meta
	return info, nil
}
