package commons

import (
	"strings"
	"testing"
)

func info(licence, artist, credit string) ImageInfo {
	var i ImageInfo
	i.ExtMetadata.LicenseShortName.Value = licence
	i.ExtMetadata.Artist.Value = artist
	i.ExtMetadata.Credit.Value = credit
	i.DescriptionURL = "https://commons.wikimedia.org/wiki/File:X.jpg"
	return i
}

func TestAllowsBlurredDerivative(t *testing.T) {
	for _, l := range []string{"CC0", "CC0 1.0", "Public domain", "CC BY 2.0", "CC BY 4.0", "CC BY-SA 3.0", "CC BY-SA 4.0"} {
		if !AllowsBlurredDerivative(l) {
			t.Errorf("%q should be allowed", l)
		}
	}
	for _, l := range []string{"CC BY-NC 4.0", "CC BY-NC-SA 4.0", "CC BY-ND 4.0", "CC BY-SA 4.0 NC", "GFDL", "", "cc by-sa 4.0", "CC BY-SA 3.0 de", " CC BY 4.0", "CC-BY-NC", "Attribution-NonCommercial", "CC BY 4.0\n"} {
		if AllowsBlurredDerivative(l) {
			t.Errorf("%q should be rejected", l)
		}
	}
}

func TestCreditFor(t *testing.T) {
	c, ok := CreditFor(info("CC BY-SA 4.0", `<a href="//commons.wikimedia.org/wiki/User:J">Jane Doe</a>`, ""))
	if !ok || c.Author != "Jane Doe" || c.Licence != "CC BY-SA 4.0" || c.SourceURL != "https://commons.wikimedia.org/wiki/File:X.jpg" {
		t.Fatalf("got %+v ok=%v", c, ok)
	}
	c, ok = CreditFor(info("CC BY 4.0", "", "Own work"))
	if !ok || c.Author != "Own work" {
		t.Fatalf("credit fallback: got %+v ok=%v", c, ok)
	}
	if _, ok := CreditFor(info("CC BY 4.0", "", "")); ok {
		t.Error("no author must fail")
	}
	if _, ok := CreditFor(info("", "Jane", "")); ok {
		t.Error("no licence must fail")
	}
}

func TestNamedCreditFor(t *testing.T) {
	cases := []struct {
		name, artist, credit string
		ok                   bool
	}{
		{"named artist", "Jane Doe", "", true},
		{"markup artist", `<a href="x">Jane Doe</a>`, "", true},
		{"own work credit only", "", "Own work", false},
		{"own work lower", "", "own work", false},
		{"own work in markup", `<span> OWN  Work </span>`, "", false},
		{"own work artist", "Own work", "", false},
		{"empty", "", "", false},
		{"original uploader", "", "Own work by the original uploader", false},
		{"original uploader dot", "", "Own work by the original uploader.", false},
		{"self published", "", "Self-published work", false},
		{"unknown", "", "Unknown", false},
		{"unknown dot", "Unknown.", "", false},
		{"unknown author", "", "unknown author", false},
		{"name containing unknown", "Unknown Pleasures Studio", "", true},
		{"entity script only", "&lt;script&gt;alert(1)&lt;/script&gt;", "", true},
		{"entity then plain", "Jane &lt;b&gt;Doe", "", true},
		{"unterminated tag", "<img src=x onerror=alert(1)", "", false},
		{"unterminated after name", "Jane <img src=x", "", false},
		{"own work artist but named credit", "Own work", "Photo by Jane", false},
	}
	for _, tc := range cases {
		_, ok := NamedCreditFor(info("CC BY-SA 4.0", tc.artist, tc.credit))
		if ok != tc.ok {
			t.Errorf("%s: ok=%v want %v", tc.name, ok, tc.ok)
		}
	}
	if _, ok := NamedCreditFor(info("", "Jane", "")); ok {
		t.Error("no licence must fail")
	}
}

func TestCleanHTML(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"link", `<a href="//x">Jane Doe</a>`, "Jane Doe"},
		{"entity text", "Jane &amp; John", "Jane & John"},
		{"entity script", "&lt;script&gt;alert(1)&lt;/script&gt;", "alert(1)"},
		{"entity bold", "Jane &lt;b&gt;Doe", "Jane Doe"},
		{"unterminated", "<img src=x onerror=alert(1)", ""},
		{"stray close", "a > b", ""},
		{"double encoded unterminated", "&lt;img src=x", ""},
	}
	for _, tc := range cases {
		got := CleanHTML(tc.in)
		if got != tc.want {
			t.Errorf("%s: CleanHTML(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
		if strings.ContainsAny(got, "<>") {
			t.Errorf("%s: result %q still holds markup", tc.name, got)
		}
	}
}
