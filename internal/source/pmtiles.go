package source

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"sort"

	"mapmygo/internal/cache"
)

const (
	pmtilesHeaderLen = 127
	pmtilesVersion   = 3
	pmtilesLeafCache = 64
	pmtilesMaxRead   = 1 << 30
)

type pmHeader struct {
	rootOffset, rootLength         uint64
	metadataOffset, metadataLength uint64
	leafOffset                     uint64
	dataOffset                     uint64
	internalCompression            uint8
	tileCompression                uint8
	tileType                       uint8
	minZoom, maxZoom               uint8
	bounds                         [4]int32
}

type pmEntry struct {
	tileID    uint64
	runLength uint32
	offset    uint64
	length    uint32
}

type PMTiles struct {
	f       *os.File
	hdr     pmHeader
	root    []pmEntry
	leaves  *cache.LRU[uint64, []pmEntry]
	tileEnc Encoding
	meta    Metadata
}

func openPMTiles(path string) (*PMTiles, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	p := &PMTiles{f: f, leaves: cache.NewLRU[uint64, []pmEntry](pmtilesLeafCache)}
	if err := p.load(); err != nil {
		f.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return p, nil
}

func (p *PMTiles) load() error {
	hb, err := p.readAt(0, pmtilesHeaderLen)
	if err != nil {
		return err
	}
	h, err := parseHeader(hb)
	if err != nil {
		return err
	}
	p.hdr = h

	tileEnc, err := pmEncoding(h.tileCompression)
	if err != nil {
		return fmt.Errorf("tile compression: %w", err)
	}
	p.tileEnc = tileEnc

	rootBytes, err := p.readAt(h.rootOffset, h.rootLength)
	if err != nil {
		return err
	}
	p.root, err = decodeDirectory(rootBytes, h.internalCompression)
	if err != nil {
		return fmt.Errorf("root directory: %w", err)
	}

	metaBytes, err := p.readAt(h.metadataOffset, h.metadataLength)
	if err != nil {
		return err
	}
	metaEnc, err := pmEncoding(h.internalCompression)
	if err != nil {
		return fmt.Errorf("metadata compression: %w", err)
	}
	metaJSON, err := Decompress(metaBytes, metaEnc)
	if err != nil {
		return fmt.Errorf("metadata: %w", err)
	}
	jm, err := parseJSONMeta(metaJSON)
	if err != nil {
		return err
	}

	format, err := pmFormat(h.tileType)
	if err != nil {
		return err
	}

	p.meta = Metadata{
		Name:         jm.Name,
		Format:       format,
		Bounds:       [4]float64{e7(h.bounds[0]), e7(h.bounds[1]), e7(h.bounds[2]), e7(h.bounds[3])},
		MinZoom:      int(h.minZoom),
		MaxZoom:      int(h.maxZoom),
		Attribution:  jm.Attribution,
		VectorLayers: jm.layerIDs(),
	}
	return nil
}

func parseHeader(b []byte) (pmHeader, error) {
	var h pmHeader
	if len(b) < pmtilesHeaderLen || !bytes.HasPrefix(b, pmtilesMagic) {
		return h, fmt.Errorf("not a PMTiles file")
	}
	if b[7] != pmtilesVersion {
		return h, fmt.Errorf("unsupported PMTiles version %d", b[7])
	}
	le := binary.LittleEndian
	h = pmHeader{
		rootOffset:          le.Uint64(b[8:]),
		rootLength:          le.Uint64(b[16:]),
		metadataOffset:      le.Uint64(b[24:]),
		metadataLength:      le.Uint64(b[32:]),
		leafOffset:          le.Uint64(b[40:]),
		dataOffset:          le.Uint64(b[56:]),
		internalCompression: b[97],
		tileCompression:     b[98],
		tileType:            b[99],
		minZoom:             b[100],
		maxZoom:             b[101],
	}
	for i := range h.bounds {
		h.bounds[i] = int32(le.Uint32(b[102+4*i:]))
	}
	return h, nil
}

func pmFormat(t uint8) (Format, error) {
	switch t {
	case 1:
		return FormatPBF, nil
	case 2:
		return FormatPNG, nil
	case 3:
		return FormatJPG, nil
	case 4:
		return FormatWebP, nil
	}
	return "", fmt.Errorf("unsupported PMTiles tile type %d", t)
}

func pmEncoding(c uint8) (Encoding, error) {
	switch c {
	case 0, 1:
		return EncodingNone, nil
	case 2:
		return EncodingGzip, nil
	}
	return EncodingNone, fmt.Errorf("unsupported compression %d (only none and gzip are supported)", c)
}

func e7(v int32) float64 {
	return float64(v) / 1e7
}

func decodeDirectory(data []byte, comp uint8) ([]pmEntry, error) {
	enc, err := pmEncoding(comp)
	if err != nil {
		return nil, err
	}
	raw, err := Decompress(data, enc)
	if err != nil {
		return nil, err
	}
	return parseEntries(raw)
}

func parseEntries(b []byte) ([]pmEntry, error) {
	r := bytes.NewReader(b)
	n, err := binary.ReadUvarint(r)
	if err != nil {
		return nil, err
	}
	if n > uint64(len(b)) {
		return nil, fmt.Errorf("corrupt directory: %d entries", n)
	}
	entries := make([]pmEntry, n)

	var last uint64
	for i := range entries {
		d, err := binary.ReadUvarint(r)
		if err != nil {
			return nil, err
		}
		last += d
		entries[i].tileID = last
	}
	for i := range entries {
		v, err := binary.ReadUvarint(r)
		if err != nil {
			return nil, err
		}
		entries[i].runLength = uint32(v)
	}
	for i := range entries {
		v, err := binary.ReadUvarint(r)
		if err != nil {
			return nil, err
		}
		entries[i].length = uint32(v)
	}
	for i := range entries {
		v, err := binary.ReadUvarint(r)
		if err != nil {
			return nil, err
		}
		switch {
		case v == 0 && i > 0:
			entries[i].offset = entries[i-1].offset + uint64(entries[i-1].length)
		case v > 0:
			entries[i].offset = v - 1
		}
	}
	return entries, nil
}

func lookupEntry(entries []pmEntry, id uint64) (pmEntry, bool) {
	i := sort.Search(len(entries), func(i int) bool { return entries[i].tileID > id }) - 1
	if i < 0 {
		return pmEntry{}, false
	}
	return entries[i], true
}

func (p *PMTiles) leafDir(e pmEntry) ([]pmEntry, error) {
	off := p.hdr.leafOffset + e.offset
	if entries, ok := p.leaves.Get(off); ok {
		return entries, nil
	}
	b, err := p.readAt(off, uint64(e.length))
	if err != nil {
		return nil, err
	}
	entries, err := decodeDirectory(b, p.hdr.internalCompression)
	if err != nil {
		return nil, fmt.Errorf("leaf directory: %w", err)
	}
	p.leaves.Add(off, entries, 1)
	return entries, nil
}

func (p *PMTiles) find(id uint64) (pmEntry, error) {
	e, ok := lookupEntry(p.root, id)
	if !ok {
		return pmEntry{}, ErrNotFound
	}
	if e.runLength == 0 {
		leaf, err := p.leafDir(e)
		if err != nil {
			return pmEntry{}, err
		}
		e, ok = lookupEntry(leaf, id)
		if !ok || e.runLength == 0 {
			return pmEntry{}, ErrNotFound
		}
	}
	if id-e.tileID >= uint64(e.runLength) {
		return pmEntry{}, ErrNotFound
	}
	return e, nil
}

func (p *PMTiles) Metadata() Metadata {
	return p.meta
}

func (p *PMTiles) Get(z, x, y int) ([]byte, Encoding, error) {
	e, err := p.find(zxyToID(z, x, y))
	if err != nil {
		return nil, EncodingNone, err
	}
	data, err := p.readAt(p.hdr.dataOffset+e.offset, uint64(e.length))
	if err != nil {
		return nil, EncodingNone, err
	}
	return data, p.tileEnc, nil
}

func (p *PMTiles) Close() error {
	return p.f.Close()
}

func (p *PMTiles) readAt(off, n uint64) ([]byte, error) {
	if n > pmtilesMaxRead {
		return nil, fmt.Errorf("read of %d bytes at offset %d exceeds limit", n, off)
	}
	buf := make([]byte, n)
	read, err := p.f.ReadAt(buf, int64(off))
	if read < len(buf) {
		if err == nil || err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return nil, fmt.Errorf("reading %d bytes at offset %d: %w", n, off, err)
	}
	return buf, nil
}
