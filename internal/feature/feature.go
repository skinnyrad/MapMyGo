// Package feature holds map features in a form shared by the readers and the tiler.
package feature

import (
	"math"

	"github.com/paulmach/orb"
)

// Feature is one classified geometry. Geom is in world coordinates: x and y
// in [0, 1], with y increasing southward, as in Web Mercator tiling.
type Feature struct {
	Kind uint8 // index into classify.Kinds
	Attr uint8 // admin_level for boundaries, otherwise 0
	Geom orb.Geometry
}

// earthRadius is the Web Mercator sphere radius in metres.
const earthRadius = 6378137.0

// LonLatToWorld projects a longitude and latitude in degrees to world coordinates.
func LonLatToWorld(lon, lat float64) orb.Point {
	x := (lon + 180) / 360
	s := math.Sin(lat * math.Pi / 180)
	s = math.Max(-0.9999, math.Min(0.9999, s))
	y := 0.5 - math.Log((1+s)/(1-s))/(4*math.Pi)
	return orb.Point{x, y}
}

// MercatorToWorld converts EPSG:3857 metres to world coordinates.
func MercatorToWorld(x, y float64) orb.Point {
	return orb.Point{0.5 + x/(2*math.Pi*earthRadius), 0.5 - y/(2*math.Pi*earthRadius)}
}
