package osm

import (
	"github.com/paulmach/orb"
	"github.com/paulmach/orb/planar"
)

// assemble builds a multipolygon from the outer and inner member ways of a
// relation. Ways are joined end to end into rings. Each inner ring is attached
// to the first outer ring that contains it. Rings that do not close are dropped.
func assemble(outers, inners [][]orb.Point) orb.MultiPolygon {
	var mp orb.MultiPolygon
	for _, r := range joinRings(outers) {
		mp = append(mp, orb.Polygon{r})
	}
	for _, r := range joinRings(inners) {
		for i := range mp {
			if planar.PolygonContains(mp[i], r[0]) {
				mp[i] = append(mp[i], r)
				break
			}
		}
	}
	return mp
}

// joinRings joins segments that share endpoints into closed rings.
func joinRings(segs [][]orb.Point) []orb.Ring {
	used := make([]bool, len(segs))
	var rings []orb.Ring
	for i := range segs {
		if used[i] {
			continue
		}
		used[i] = true
		ring := append([]orb.Point(nil), segs[i]...)
		for {
			if len(ring) >= 4 && ring[0] == ring[len(ring)-1] {
				rings = append(rings, ring)
				break
			}
			end := ring[len(ring)-1]
			found := false
			for j := range segs {
				if used[j] {
					continue
				}
				s := segs[j]
				if s[0] == end {
					ring = append(ring, s[1:]...)
				} else if s[len(s)-1] == end {
					for k := len(s) - 2; k >= 0; k-- {
						ring = append(ring, s[k])
					}
				} else {
					continue
				}
				used[j] = true
				found = true
				break
			}
			if !found {
				break
			}
		}
	}
	return rings
}
