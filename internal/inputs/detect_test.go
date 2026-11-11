package inputs

import (
	"archive/zip"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"mapmygo/internal/mbtiles"
)

func writeTemp(t *testing.T, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// pbfHeaderBlob returns the start of an OSM PBF file: a 4-byte length and a
// BlobHeader whose type is "OSMHeader".
func pbfHeaderBlob() []byte {
	header := append([]byte{0x0a, 9}, []byte("OSMHeader")...)
	out := make([]byte, 4)
	binary.BigEndian.PutUint32(out, uint32(len(header)))
	return append(out, header...)
}

func TestDetectPBF(t *testing.T) {
	p := writeTemp(t, "extract.osm.pbf", pbfHeaderBlob())
	k, err := Detect(p)
	if err != nil || k != PBF {
		t.Fatalf("Detect = %v, %v; want pbf", k, err)
	}
}

func TestDetectRealPBFIfPresent(t *testing.T) {
	const real = "../../us-south-261108.osm.pbf"
	if _, err := os.Stat(real); err != nil {
		t.Skip("real PBF not present")
	}
	k, err := Detect(real)
	if err != nil || k != PBF {
		t.Fatalf("Detect = %v, %v; want pbf", k, err)
	}
}

func TestDetectShapefile(t *testing.T) {
	head := make([]byte, 100)
	binary.BigEndian.PutUint32(head, 9994)
	k, err := Detect(writeTemp(t, "water.shp", head))
	if err != nil || k != Shapefile {
		t.Fatalf("Detect = %v, %v; want shapefile", k, err)
	}
}

func TestDetectZippedShapefile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "water-polygons.zip")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, _ := zw.Create("water-polygons-split-3857/water_polygons.shp")
	w.Write([]byte("x"))
	zw.Close()
	f.Close()

	k, err := Detect(p)
	if err != nil || k != Shapefile {
		t.Fatalf("Detect = %v, %v; want shapefile", k, err)
	}
}

func TestDetectZipWithoutShapefileFails(t *testing.T) {
	p := filepath.Join(t.TempDir(), "notes.zip")
	f, _ := os.Create(p)
	zw := zip.NewWriter(f)
	w, _ := zw.Create("readme.txt")
	w.Write([]byte("x"))
	zw.Close()
	f.Close()

	if _, err := Detect(p); err == nil {
		t.Fatal("expected an error for a zip without a shapefile")
	}
}

func TestDetectMBTilesAndPMTiles(t *testing.T) {
	mb := filepath.Join(t.TempDir(), "x.mbtiles")
	db, err := mbtiles.Create(mb)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	if k, err := Detect(mb); err != nil || k != MBTiles {
		t.Fatalf("Detect mbtiles = %v, %v", k, err)
	}

	pm := writeTemp(t, "x.pmtiles", []byte("PMTiles\x03 rest of header"))
	if k, err := Detect(pm); err != nil || k != PMTiles {
		t.Fatalf("Detect pmtiles = %v, %v", k, err)
	}
}

func TestUnknownFileIsAnError(t *testing.T) {
	p := writeTemp(t, "photo.osm.pbf", []byte("this is a jpeg, honest"))
	if _, err := Detect(p); err == nil {
		t.Fatal("expected an error for an unknown file, even with a .osm.pbf name")
	}
}

func TestRequireRejectsOtherKinds(t *testing.T) {
	pm := writeTemp(t, "x.pmtiles", []byte("PMTiles\x03"))
	if _, err := Require(pm, MBTiles); err == nil {
		t.Fatal("Require should reject PMTiles when only MBTiles is wanted")
	}
}
