package trip

import "github.com/FACorreiaa/loci-connect-api/pkg/placematch"

// rainWords are the words of a plan's category that put a visit outdoors
// (true) or indoors (false). Categories are free text from the model
// ("Botanical Garden", "Rooftop Bar"), so this reads words, the way
// placecheck's venueWords does, not a fixed list of values.
var rainWords = func() map[string]bool {
	out := map[string]bool{}
	for _, w := range []string{
		"park", "garden", "gardens", "beach", "viewpoint", "miradouro", "mirador", "lookout",
		"square", "plaza", "praca", "promenade", "waterfront", "trail", "hike", "hiking", "walk",
		"nature", "lake", "river", "harbour", "harbor", "pier", "bridge", "street",
		"neighborhood", "neighbourhood", "district", "zoo", "botanical", "cemetery", "ruins",
		"monument", "vineyard", "rooftop", "outdoor",
	} {
		out[w] = true
	}
	for _, w := range []string{
		"museum", "museu", "museo", "gallery", "galeria", "church", "cathedral", "basilica",
		"chapel", "monastery", "palace", "library", "aquarium", "theatre", "theater", "cinema",
		"restaurant", "restaurante", "cafe", "coffee", "bakery", "pastry", "bar", "pub", "tavern",
		"winery", "shop", "shopping", "mall", "store", "bookshop", "bookstore", "spa", "indoor",
	} {
		out[w] = false
	}
	return out
}()

// rainSide reads category's words: whether any is an outdoor word, and
// whether any is an indoor word.
func rainSide(category string) (outdoor, indoor bool) {
	for w := range placematch.Tokens(category) {
		if out, ok := rainWords[w]; ok {
			outdoor = outdoor || out
			indoor = indoor || !out
		}
	}
	return outdoor, indoor
}

// IsOutdoor reports whether a stop of this category is visited outdoors:
// its category has an outdoor word and no indoor one. A category with
// both ("Rooftop Bar") or neither ("Experience") is neither.
func IsOutdoor(category string) bool {
	out, in := rainSide(category)
	return out && !in
}

// IsIndoor reports whether a stop of this category is visited indoors: its
// category has an indoor word and no outdoor one.
func IsIndoor(category string) bool {
	out, in := rainSide(category)
	return in && !out
}
