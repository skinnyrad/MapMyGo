package classify

// POI works out how tilemaker's OpenMapTiles profile writes a point of interest:
// its class, subclass and rank (process-openmaptiles.lua, GetPOIRank). The tables
// are in poi_tables.go. Where an element has tags for several kinds of POI the
// first key in poiKeys wins; tilemaker's own choice depends on Lua's table order,
// which is not defined, so this is a fixed order.
func POI(t map[string]string) (class, subclass string, rank int, ok bool) {
	for _, k := range poiKeys {
		v := t[k]
		if v == "" || !poiTags[k][v] {
			continue
		}
		class = poiClasses[v]
		if class == "" {
			class = poiTagsAsClass[k]
		}
		if class == "" {
			class = v
		}
		rank = 25
		if r, ok := poiClassRanks[class]; ok {
			rank = r
		}
		if sk, ok := poiSubClasses[v]; ok {
			class = v
			v = t[sk]
		}
		return class, v, rank, true
	}
	if v := t["shop"]; v != "" {
		return "shop", v, poiClassRanks["shop"], true
	}
	if v := t["office"]; v != "" {
		return "office", v, poiClassRanks["office"], true
	}
	return "", "", 0, false
}

// poiKindName is the name of the kind a POI class belongs to: the class when the
// table has a kind for it, otherwise "other".
func poiKindName(class string) string {
	if _, ok := index[[2]string{"poi", class}]; ok {
		return class
	}
	return "other"
}

// capitalLevel is the admin level a place is the capital of, or 0.
func capitalLevel(capital string) int {
	if capital == "yes" {
		return 2
	}
	n, ok := parseNumber(capital)
	if !ok || n == 0 {
		return 0
	}
	return int(n)
}

// placeRank ports calcRank: the rank of a city or town (or any capital) from its
// population, or 0 for none.
func placeRank(place string, pop float64, capital int) int {
	if capital >= 2 && capital <= 4 {
		rank := capital
		switch {
		case pop > 3e6:
			rank -= 2
		case pop > 1e6:
			rank--
		case pop < 100000:
			rank += 2
		case pop < 50000:
			rank += 3
		}
		// A village marked as a capital must not rank like an important city.
		if place != "city" {
			rank += 3
			if place != "town" {
				rank += 2
			}
		}
		return rank
	}
	if place != "city" && place != "town" {
		return 0
	}
	for i, limit := range []float64{3e6, 1e6, 5e5, 2e5, 1e5, 75000, 50000, 25000, 10000} {
		if pop > limit {
			return i + 1
		}
	}
	return 10
}
