package commons

import "regexp"

// WikidataEndpoint is the Wikidata API. A place's item names the picture that
// stands for it (P18) and its category on Commons (P373).
const WikidataEndpoint = "https://www.wikidata.org/w/api.php"

var itemIDPattern = regexp.MustCompile(`^Q[1-9][0-9]*$`)

// IsItemID reports whether s is a Wikidata item id such as "Q215003". Ids come
// from third-party data and are sent back as parameters, so check them first.
func IsItemID(s string) bool { return itemIDPattern.MatchString(s) }

// TextClaim is one statement of a Wikidata item whose value is text, such as a
// file or category name.
type TextClaim struct {
	Rank     string `json:"rank"`
	Mainsnak struct {
		Datavalue struct {
			Value string `json:"value"`
		} `json:"datavalue"`
	} `json:"mainsnak"`
}

// PickText returns the value to use: the first preferred claim's, then the first
// normal one's, never a deprecated one's. Empty means there is none.
func PickText(claims []TextClaim) string {
	normal := ""
	for _, c := range claims {
		v := c.Mainsnak.Datavalue.Value
		if v == "" {
			continue
		}
		switch c.Rank {
		case "preferred":
			return v
		case "normal":
			if normal == "" {
				normal = v
			}
		}
	}
	return normal
}
