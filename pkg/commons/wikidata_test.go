package commons

import (
	"encoding/json"
	"testing"
)

func TestPickText(t *testing.T) {
	for _, tc := range []struct{ name, claims, want string }{
		{"none", `[]`, ""},
		{"first normal", `[{"rank":"normal","mainsnak":{"datavalue":{"value":"a.jpg"}}},{"rank":"normal","mainsnak":{"datavalue":{"value":"b.jpg"}}}]`, "a.jpg"},
		{"preferred wins", `[{"rank":"normal","mainsnak":{"datavalue":{"value":"a.jpg"}}},{"rank":"preferred","mainsnak":{"datavalue":{"value":"b.jpg"}}}]`, "b.jpg"},
		{"never deprecated", `[{"rank":"deprecated","mainsnak":{"datavalue":{"value":"a.jpg"}}}]`, ""},
		{"no value", `[{"rank":"preferred","mainsnak":{"snaktype":"somevalue"}}]`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var claims []TextClaim
			if err := json.Unmarshal([]byte(tc.claims), &claims); err != nil {
				t.Fatal(err)
			}
			if got := PickText(claims); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestIsItemID(t *testing.T) {
	for id, want := range map[string]bool{"Q215003": true, "": false, "Q0": false, "P18": false, "Q1|Q2": false, " Q1": false} {
		if IsItemID(id) != want {
			t.Errorf("IsItemID(%q) = %v", id, !want)
		}
	}
}
