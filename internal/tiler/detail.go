package tiler

// How much detail a tile keeps, by zoom and layer.
//
// Detail was thrown away at every zoom: lines and outlines were simplified to
// within 8 tile units (about 4 m at zoom 14, 8 m at zoom 13 in this region) and
// polygons under 64 square units (about 16 m² at zoom 14) were dropped. At low
// zooms that keeps tiles small, and a viewer cannot tell. At zoom 13 and 14 it
// can, and past zoom 14 the server enlarges the zoom 14 tile, so the loss grows
// with the magnification. Tilemaker simplifies only below zoom 13 (below 12 for
// water, waterways and boundaries) and keeps every building, so from zoom 13 up
// the tiles keep the geometry as it is.

import "mapmygo/internal/classify"

const (
	// fullDetailZoom and finer: nothing is simplified, and polygons are not
	// dropped for being small.
	fullDetailZoom = 13

	// degenerateArea is the smallest polygon kept at full detail, in square tile
	// units: below it the outline has collapsed to a point or a sliver that no
	// zoom could show. At zoom 14 a unit is half a metre, so this is a quarter of
	// a square metre.
	degenerateArea = 1.0
)

// simplifyBelow lists the layers that stop being simplified earlier than the
// rest, as tilemaker's `simplify_below` does.
var simplifyBelow = map[string]int{
	"water":    12,
	"waterway": 12,
	"boundary": 12,
}

// defaultSimplifyBelow is the zoom from which a layer is not simplified.
const defaultSimplifyBelow = fullDetailZoom

// simplifyTolerance is how far, in tile units, simplification may move a line:
// tilemaker's simplify_level is 0.0003 degrees of longitude at the last zoom
// below simplify_below and doubles with each zoom out, which is the same number
// of tile units (about 3.4 pixels of a 256 pixel tile) at every zoom. A layer that
// stops being simplified a zoom earlier (water, waterways, boundaries) has the
// level at a zoom one finer, so half the units.
var simplifyTolerance = map[int]float64{
	defaultSimplifyBelow:     0.0003 / (360.0 / (4096 * (1 << 12))), // level at zoom 12
	defaultSimplifyBelow - 1: 0.0003 / (360.0 / (4096 * (1 << 11))), // level at zoom 11
}

// kindTolerance is the tolerance for each kind, from the zoom it stops at.
var kindTolerance []float64

// kindSimplifyBelow gives, for each kind, the zoom from which it is not simplified.
var kindSimplifyBelow []int

func init() {
	kindSimplifyBelow = make([]int, len(classify.Kinds))
	kindTolerance = make([]float64, len(classify.Kinds))
	for i, k := range classify.Kinds {
		z, ok := simplifyBelow[k.Layer]
		if !ok {
			z = defaultSimplifyBelow
		}
		kindSimplifyBelow[i] = z
		kindTolerance[i] = simplifyTolerance[z]
	}
}

// tolSqAt returns the squared simplification tolerance for a feature of the given
// kind at zoom z, in tile units, or 0 for no simplification.
func tolSqAt(kind uint8, z int) float64 {
	if z >= kindSimplifyBelow[kind] {
		return 0
	}
	return kindTolerance[kind] * kindTolerance[kind]
}

// minAreaAt returns the smallest polygon, in square tile units, that a tile at
// zoom z keeps.
func minAreaAt(z int) float64 {
	return degenerateArea
}

// combineLinesBelow is the zoom below which all the lines of a layer that have
// the same attributes are written as one feature, as tilemaker's `combine_below`
// does. A road network is tens of thousands of ways but only a handful of
// classes, so a tile of roads becomes a few features instead of hundreds, which
// saves the per-feature overhead and the repeated tags, and compresses better.
// Merging keeps every vertex of every line; it only changes which feature owns
// them. It is a variable so that tests can turn it off.
var combineLinesBelow = 14

// combinePoints merges the points of a layer that have the same attributes into
// one multipoint feature, as tilemaker does (combine_points). A variable so tests
// can compare features one by one.
var combinePoints = true
