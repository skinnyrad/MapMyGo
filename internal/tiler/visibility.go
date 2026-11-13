package tiler

import "mapmygo/internal/classify"

// visibility decides the first zoom each feature appears at. A feature has its
// kind's zoom, which the configuration sets. For the kinds with the area rule a
// polygon's size also counts: it appears at the later of the two, so a big
// building still waits for zoom 13 and a small lake for zoom 6, but a tiny
// building waits for zoom 14 however it is configured.
//
// Residential land is tilemaker's special case: a small piece keeps the kind's
// zoom, but a big one comes at the zoom its size gives it, never before its
// layer starts. (The kind's zoom is not applied to the big ones: that zoom is
// for small land, and a large residential area is meant to come much earlier.)
type visibility struct {
	enabled []bool              // whether each kind is shown at all
	kindMin []int               // the kind's zoom, with its layer's minimum zoom applied
	floor   []int               // the layer's minimum zoom, per kind
	area    []classify.AreaRule // the rule in force for each kind; nil or NoArea for none
}

func (o Options) visibility() visibility {
	return visibility{enabled: o.KindEnabled, kindMin: o.KindMinZoom, floor: o.KindFloor, area: o.KindArea}
}

// minZoom returns the first zoom feature i appears at.
func (v visibility) minZoom(src Source, i uint32) int {
	k := src.Kind(int(i))
	z := v.kindMin[k]
	if int(k) >= len(v.area) {
		return z
	}
	switch v.area[k] {
	case classify.ByArea:
		z = max(z, src.AreaZoom(int(i)))
	case classify.ResidentialArea:
		if a := src.AreaZoom(int(i)); a > 0 {
			floor := 0
			if int(k) < len(v.floor) {
				floor = v.floor[k]
			}
			z = max(a, floor)
		}
	}
	return z
}
