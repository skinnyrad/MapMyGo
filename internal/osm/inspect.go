package osm

// Read-only summaries of PBF and shapefile inputs, for the info command. They
// read as little as they can: the PBF header and block index, or the shapefile
// header and first record. Counting every element or record is left to the
// caller's "all" option.

import (
	"archive/zip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/paulmach/orb"

	"mapmygo/internal/progress"
)

// PBFInfo describes an OSM PBF file.
type PBFInfo struct {
	Bounds                 [4]float64 // west, south, east, north, in degrees
	HasBounds              bool
	RequiredFeatures       []string
	OptionalFeatures       []string
	WritingProgram         string
	Source                 string
	ReplicationTime        int64 // Unix seconds; 0 when absent
	ReplicationSeq         int64
	ReplicationURL         string
	Blocks                 int // OSMData blocks
	NodeBlocks             int // blocks that hold nodes, ways, relations (a block at a boundary counts for both)
	WayBlocks              int
	RelationBlocks         int
	Counted                bool // Nodes, Ways and Relations are filled in
	Nodes, Ways, Relations int64
}

// InspectPBF reads the header and block index of a PBF file. With all, it also
// counts every node, way and relation, which reads the whole file.
func InspectPBF(path string, all bool) (PBFInfo, error) {
	var info PBFInfo
	p, err := openPBF(path)
	if err != nil {
		return info, err
	}
	defer p.Close()
	if err := readPBFHeader(p.f, &info); err != nil {
		return info, fmt.Errorf("%s: %w", path, err)
	}
	info.Blocks = len(p.blocks)
	nodes, ways, rels, err := p.spans()
	if err != nil {
		return info, fmt.Errorf("%s: %w", path, err)
	}
	info.NodeBlocks = nodes.hi - nodes.lo
	info.WayBlocks = ways.hi - ways.lo
	info.RelationBlocks = rels.hi - rels.lo
	if !all {
		return info, nil
	}

	var total int64
	for _, b := range p.blocks {
		total += int64(b.size)
	}
	st := progress.Start("counting elements: "+path, "bytes", total)
	defer st.Finish()
	var counts [3]int64
	err = blockPipeline(p, span{0, len(p.blocks)}, runtime.NumCPU(), st,
		func() func(pb *primBlock) ([3]int64, error) { return countBlock },
		func(c [3]int64) error {
			for i := range counts {
				counts[i] += c[i]
			}
			return nil
		})
	if err != nil {
		return info, fmt.Errorf("%s: %w", path, err)
	}
	info.Counted = true
	info.Nodes, info.Ways, info.Relations = counts[0], counts[1], counts[2]
	return info, nil
}

// readPBFHeader fills info from the OSMHeader blob at the start of f.
func readPBFHeader(f *os.File, info *PBFInfo) error {
	var lenBuf [4]byte
	if _, err := f.ReadAt(lenBuf[:], 0); err != nil {
		return err
	}
	hl := int(binary.BigEndian.Uint32(lenBuf[:]))
	if hl <= 0 || hl > maxHeaderSize {
		return fmt.Errorf("invalid blob header size %d", hl)
	}
	hdr := make([]byte, hl)
	if _, err := f.ReadAt(hdr, 4); err != nil {
		return err
	}
	typ, size := parseBlobHeader(hdr)
	if typ != "OSMHeader" || size <= 0 || size > maxBlobSize {
		return errors.New("no OSMHeader blob")
	}
	var r blockReader
	data, err := r.read(f, blockRef{off: 4 + int64(hl), size: size})
	if err != nil {
		return err
	}
	for b := pbReader(data); len(b) > 0; {
		var field, wt int
		var v uint64
		var val []byte
		var ok bool
		field, wt, v, val, b, ok = b.nextField()
		if !ok {
			return errors.New("corrupt header block")
		}
		switch {
		case field == 1 && wt == 2:
			var left, right, top, bottom int64
			for c := pbReader(val); len(c) > 0; {
				var f2, w2 int
				var v2 uint64
				f2, w2, v2, _, c, ok = c.nextField()
				if !ok {
					return errors.New("corrupt header bbox")
				}
				if w2 != 0 {
					continue
				}
				switch f2 {
				case 1:
					left = zigzag(v2)
				case 2:
					right = zigzag(v2)
				case 3:
					top = zigzag(v2)
				case 4:
					bottom = zigzag(v2)
				}
			}
			info.Bounds = [4]float64{float64(left) * 1e-9, float64(bottom) * 1e-9, float64(right) * 1e-9, float64(top) * 1e-9}
			info.HasBounds = true
		case field == 4 && wt == 2:
			info.RequiredFeatures = append(info.RequiredFeatures, string(val))
		case field == 5 && wt == 2:
			info.OptionalFeatures = append(info.OptionalFeatures, string(val))
		case field == 16 && wt == 2:
			info.WritingProgram = string(val)
		case field == 17 && wt == 2:
			info.Source = string(val)
		case field == 32 && wt == 0:
			info.ReplicationTime = int64(v)
		case field == 33 && wt == 0:
			info.ReplicationSeq = int64(v)
		case field == 34 && wt == 2:
			info.ReplicationURL = string(val)
		}
	}
	return nil
}

// countBlock counts the nodes, ways and relations of one block.
func countBlock(pb *primBlock) ([3]int64, error) {
	var n [3]int64
	for _, g := range pb.groups {
		for b := pbReader(g.data); len(b) > 0; {
			var field, wt int
			var val []byte
			var ok bool
			field, wt, _, val, b, ok = b.nextField()
			if !ok {
				return n, errors.New("corrupt group")
			}
			if wt != 2 {
				continue
			}
			switch field {
			case 1:
				n[typeNode]++
			case 2:
				c, err := denseCount(val)
				if err != nil {
					return n, err
				}
				n[typeNode] += c
			case 3:
				n[typeWay]++
			case 4:
				n[typeRelation]++
			}
		}
	}
	return n, nil
}

// denseCount returns the number of nodes in a DenseNodes message: the number of
// values in its packed id list.
func denseCount(data []byte) (int64, error) {
	for b := pbReader(data); len(b) > 0; {
		field, wt, _, val, rest, ok := b.nextField()
		if !ok {
			return 0, errors.New("corrupt dense nodes")
		}
		b = rest
		if field != 1 || wt != 2 {
			continue
		}
		var n int64
		for len(val) > 0 {
			_, k := binary.Uvarint(val)
			if k <= 0 {
				return 0, errors.New("corrupt dense ids")
			}
			val = val[k:]
			n++
		}
		return n, nil
	}
	return 0, nil
}

// ShapefileInfo describes a shapefile, or the shapefile inside a zip.
type ShapefileInfo struct {
	Name       string // the .shp file's name
	Size       int64  // its size in bytes
	ShapeType  uint32
	TypeName   string
	Bounds     [4]float64 // west/south/east/north as stored in the file
	Projection string     // "degrees" or "Web Mercator metres"
	Records    int
	HasRecords bool // Records is known
	Style      string
	Sidecars   []string // other files beside it: shx, dbf, prj, ...
	PRJ        string   // text of the .prj file, if any

	Detailed bool // the fields below are filled in
	ByType   map[string]int
	Rings    int64
	Points   int64
}

var shapeTypeNames = map[uint32]string{
	0: "Null", 1: "Point", 3: "PolyLine", 5: "Polygon", 8: "MultiPoint",
	11: "PointZ", 13: "PolyLineZ", 15: "PolygonZ", 18: "MultiPointZ",
	21: "PointM", 23: "PolyLineM", 25: "PolygonM", 28: "MultiPointM", 31: "MultiPatch",
}

func shapeTypeName(t uint32) string {
	if n, ok := shapeTypeNames[t]; ok {
		return n
	}
	return fmt.Sprintf("type %d", t)
}

// InspectShapefile summarises a .shp file, or a zip that contains one. It reads
// the file header and the first record. A plain .shp, or a zip with a .shx index
// inside, also gives the record count without reading the rest. With all, it
// reads every record (extracting a zip to a temporary directory first).
func InspectShapefile(path string, all bool) (ShapefileInfo, error) {
	var si ShapefileInfo
	isZip := !strings.HasSuffix(strings.ToLower(path), ".shp")

	// open returns the named file beside the shapefile, or nil.
	var open func(ext string) (io.ReadCloser, int64)
	var closeAll func()
	if isZip {
		zr, err := zip.OpenReader(path)
		if err != nil {
			return si, err
		}
		closeAll = func() { zr.Close() }
		var stem string
		for _, f := range zr.File {
			if strings.EqualFold(filepath.Ext(f.Name), ".shp") {
				si.Name = f.Name
				stem = strings.TrimSuffix(f.Name, filepath.Ext(f.Name))
				break
			}
		}
		if si.Name == "" {
			closeAll()
			return si, fmt.Errorf("%s: no .shp file inside the zip", path)
		}
		open = func(ext string) (io.ReadCloser, int64) {
			for _, f := range zr.File {
				if strings.EqualFold(f.Name, stem+"."+ext) {
					rc, err := f.Open()
					if err != nil {
						return nil, 0
					}
					return rc, int64(f.UncompressedSize64)
				}
			}
			return nil, 0
		}
	} else {
		closeAll = func() {}
		si.Name = filepath.Base(path)
		stem := strings.TrimSuffix(path, filepath.Ext(path))
		open = func(ext string) (io.ReadCloser, int64) {
			for _, p := range []string{stem + "." + ext, stem + "." + strings.ToUpper(ext)} {
				if f, err := os.Open(p); err == nil {
					st, err := f.Stat()
					if err != nil {
						f.Close()
						return nil, 0
					}
					return f, st.Size()
				}
			}
			return nil, 0
		}
	}
	defer closeAll()

	shp, size := open("shp")
	if shp == nil {
		return si, fmt.Errorf("%s: cannot read the .shp file", path)
	}
	defer shp.Close()
	si.Size = size

	head := make([]byte, 100)
	if _, err := io.ReadFull(shp, head); err != nil || binary.BigEndian.Uint32(head) != 9994 {
		return si, fmt.Errorf("%s: not a shapefile", path)
	}
	si.ShapeType = binary.LittleEndian.Uint32(head[32:])
	si.TypeName = shapeTypeName(si.ShapeType)
	box := shpBox{}
	f64 := func(b []byte, i int) float64 { return math.Float64frombits(binary.LittleEndian.Uint64(b[i:])) }
	box = shpBox{f64(head, 36), f64(head, 44), f64(head, 52), f64(head, 60)}
	si.Bounds = [4]float64{box.minX, box.minY, box.maxX, box.maxY}
	project := projector(box)
	degrees := box.minX >= -180.5 && box.maxX <= 180.5 && box.minY >= -90.5 && box.maxY <= 90.5
	if degrees {
		si.Projection = "degrees (longitude, latitude)"
	} else {
		si.Projection = "Web Mercator metres (EPSG:3857)"
	}

	// Sidecar files.
	for _, ext := range []string{"shx", "dbf", "prj", "cpg", "sbn", "sbx", "qix"} {
		rc, n := open(ext)
		if rc == nil {
			continue
		}
		si.Sidecars = append(si.Sidecars, ext)
		switch ext {
		case "prj":
			b, _ := io.ReadAll(io.LimitReader(rc, 4096))
			si.PRJ = strings.TrimSpace(string(b))
		case "shx":
			if n >= 100 {
				si.Records, si.HasRecords = int((n-100)/8), true
			}
		}
		rc.Close()
	}
	if !si.HasRecords && !isZip {
		if sf, err := openShapefile(path); err == nil {
			si.Records, si.HasRecords = len(sf.offsets), true
			sf.close()
		}
	}

	// The first record tells the two kinds of ocean file apart.
	si.Style = describeStyle(si.ShapeType, shp, project)

	if !all {
		return si, nil
	}
	shpPath, cleanup, err := locateShapefile(path, "", nil)
	if err != nil {
		return si, err
	}
	defer cleanup()
	sf, err := openShapefile(shpPath)
	if err != nil {
		return si, fmt.Errorf("%s: %w", path, err)
	}
	defer sf.close()
	si.Detailed = true
	si.Records, si.HasRecords = len(sf.offsets), true
	si.ByType = map[string]int{}
	for i, off := range sf.offsets {
		end := len(sf.m)
		if i+1 < len(sf.offsets) {
			end = sf.offsets[i+1] - 8
		}
		rec := sf.m[off:end]
		if len(rec) < 4 {
			continue
		}
		t := binary.LittleEndian.Uint32(rec)
		si.ByType[shapeTypeName(t)]++
		if len(rec) >= 44 && isPolygonType(t) {
			si.Rings += int64(binary.LittleEndian.Uint32(rec[36:]))
			si.Points += int64(binary.LittleEndian.Uint32(rec[40:]))
		}
	}
	return si, nil
}

// describeStyle reads the first record from r (positioned just after the file
// header) and says what kind of polygons the file holds.
func describeStyle(shapeType uint32, r io.Reader, project func(x, y float64) orb.Point) string {
	if !isPolygonType(shapeType) {
		return "not polygons, so mapmygo cannot use it as ocean polygons"
	}
	var rh [8]byte
	if _, err := io.ReadFull(r, rh[:]); err != nil {
		return "polygons (no records)"
	}
	n := int(binary.BigEndian.Uint32(rh[4:])) * 2
	if n <= 0 || n > 512<<20 {
		return "polygons"
	}
	rec := make([]byte, n)
	if _, err := io.ReadFull(r, rec); err != nil {
		return "polygons"
	}
	world := orb.Bound{Min: orb.Point{-1, -1}, Max: orb.Point{2, 2}}
	rings, err := recordRings(rec, 0, project, world)
	if err == nil && isWorldOutline(rings) {
		return "world outline with land as holes (Natural Earth style ocean)"
	}
	return "separate polygons (OSM water-polygons style: pieces of sea, islands as holes)"
}
