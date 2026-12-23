// Package commons holds what every Wikimedia Commons consumer shares: the
// API's reply shape, markup cleaning, and the credit and licence rules. It
// lives outside any domain because poi imports city, so city-photo code could
// not otherwise reach the types poi parses with.
package commons

import (
	"encoding/json"
	"html"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Endpoint is the Wikimedia Commons API. Commons rather than a language
// Wikipedia: it is the media repository, its files carry structured licence and
// author metadata, and it is the same corpus every Wikipedia draws from.
const Endpoint = "https://commons.wikimedia.org/w/api.php"

// UserAgent identifies this client to Wikimedia.
//
// Required, not polite: Wikimedia blocks requests with a generic or absent
// User-Agent, and their policy asks for a contact address so they can reach an
// operator whose client misbehaves rather than silently banning it.
const UserAgent = "LugarlyBot/1.0 (https://lugarly.com; contact via https://lugarly.com) Go-http-client"

// ImageInfo is one file's imageinfo entry, with the fields consumers need.
type ImageInfo struct {
	URL            string `json:"url"`
	ThumbURL       string `json:"thumburl"`
	ThumbWidth     int    `json:"thumbwidth"`
	ThumbHeight    int    `json:"thumbheight"`
	DescriptionURL string `json:"descriptionurl"`
	ExtMetadata    struct {
		LicenseShortName struct {
			Value string `json:"value"`
		} `json:"LicenseShortName"`
		Artist struct {
			Value string `json:"value"`
		} `json:"Artist"`
		Credit struct {
			Value string `json:"value"`
		} `json:"Credit"`
	} `json:"extmetadata"`
}

// Response is the slice of the API's reply (formatversion=1) consumers need.
type Response struct {
	Query struct {
		Pages map[string]Page `json:"pages"`
	} `json:"query"`
}

// Page is one file in a Response.
type Page struct {
	Title string `json:"title"`
	// Index is the rank of a search result, from 1. Pages is a map, so the
	// reply's own order is lost. Zero when nothing was searched for.
	Index     int         `json:"index"`
	ImageInfo []ImageInfo `json:"imageinfo"`
	// Missing is present (as an empty string under formatversion=1)
	// when the file does not exist; test len(Missing) > 0.
	Missing json.RawMessage `json:"missing,omitempty"`
}

var htmlTagRE = regexp.MustCompile(`<[^>]*>`)

// CleanHTML turns Commons' markup-bearing metadata into a credit line that is
// safe to render as text.
//
// Artist and Credit arrive as HTML, usually a link to the author's user page.
// Tags are stripped, entities unescaped, and tags stripped again, because
// unescaping can itself produce markup ("&lt;b&gt;"). If an angle bracket is
// still left, for instance from an unterminated tag, the whole value is
// dropped: an empty string makes the credit fail rather than reach a surface
// that might render it.
func CleanHTML(s string) string {
	stripped := htmlTagRE.ReplaceAllString(s, " ")
	stripped = html.UnescapeString(stripped)
	stripped = htmlTagRE.ReplaceAllString(stripped, " ")
	if strings.ContainsAny(stripped, "<>") {
		return ""
	}
	return strings.Join(strings.Fields(stripped), " ")
}

// Credit is what a surface must show beside a Commons image.
type Credit struct {
	Author    string
	Licence   string
	SourceURL string
}

// CreditFor applies "no credit, no image": the licence requires naming the
// author, so an image without both a licence and an author is one we are not
// allowed to display. The Credit field stands in when Artist is empty.
func CreditFor(info ImageInfo) (Credit, bool) {
	licence := strings.TrimSpace(info.ExtMetadata.LicenseShortName.Value)
	author := CleanHTML(info.ExtMetadata.Artist.Value)
	if author == "" {
		author = CleanHTML(info.ExtMetadata.Credit.Value)
	}
	if licence == "" || author == "" {
		return Credit{}, false
	}
	return Credit{Author: author, Licence: licence, SourceURL: info.DescriptionURL}, true
}

// placeholderAuthorRE matches the stand-ins Commons shows when the uploader
// named nobody. Anchored, so a real name containing "unknown" still passes.
var placeholderAuthorRE = regexp.MustCompile(`(?i)^(own work( by the original uploader)?|self-published work|unknown( author)?)\.?$`)

// maxNamedAuthorRunes bounds a prominently shown author. A real name or
// handle fits easily; a longer Artist is usually a pasted description or
// licence text, which would swamp the credit line.
const maxNamedAuthorRunes = 120

// NamedCreditFor is CreditFor for surfaces that show the credit prominently:
// it also rejects a placeholder author such as "Own work". Commons fills Credit
// with these phrases when the uploader gave none, and under CC BY or BY-SA a
// credit that names nobody does not satisfy the attribution the licence demands.
// The author must also fit in maxNamedAuthorRunes, and the source link must be
// an https page on commons.wikimedia.org, since surfaces render it as a link.
func NamedCreditFor(info ImageInfo) (Credit, bool) {
	c, ok := CreditFor(info)
	if !ok || placeholderAuthorRE.MatchString(strings.TrimSpace(c.Author)) {
		return Credit{}, false
	}
	if utf8.RuneCountInString(c.Author) > maxNamedAuthorRunes || !isCommonsPage(c.SourceURL) {
		return Credit{}, false
	}
	return c, true
}

// isCommonsPage reports whether raw is an https URL on commons.wikimedia.org
// itself. The host is compared exactly after parsing, so a look-alike such as
// commons.wikimedia.org.example or a userinfo trick does not pass.
func isCommonsPage(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.User == nil && u.Host == "commons.wikimedia.org"
}

// blurredAllowed is anchored and exact, so "CC BY-NC 4.0", "CC BY-ND 4.0" and
// "CC BY-SA 4.0 NC" never pass on a shared prefix. Ported variants such as
// "CC BY-SA 3.0 de" are rejected too, which is a safe miss. The CC0 and public
// domain spellings were checked against live Commons responses: CC0 files
// report "CC0", public domain files report "Public domain".
var blurredAllowed = regexp.MustCompile(`^(CC0( 1\.0)?|Public domain|CC BY(-SA)? (1\.0|2\.0|2\.5|3\.0|4\.0))$`)

// AllowsBlurredDerivative reports whether the licence permits showing an
// altered (blurred) copy: CC0, CC BY, CC BY-SA and public domain only. The
// match is exact, so pass the trimmed Credit.Licence, not a raw value.
func AllowsBlurredDerivative(licence string) bool {
	return blurredAllowed.MatchString(licence)
}
