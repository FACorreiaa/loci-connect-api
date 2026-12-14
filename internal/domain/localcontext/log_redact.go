package localcontext

import (
	"errors"
	"net/url"
	"strings"
)

// redactErr renders err for a log line with the path and query string cut from
// any request URL it quotes, leaving scheme://host. Transport errors embed the
// full URL, and for the providers here that URL carries the caller's position:
// in the query for most, and in the path for WeatherKit. It only redacts the
// URL of a *url.Error: a raw URL formatted into an error with fmt.Errorf is
// not redacted.
func redactErr(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	var ue *url.Error
	if errors.As(err, &ue) {
		if u, perr := url.Parse(ue.URL); perr == nil {
			u.Path, u.RawPath, u.RawQuery = "", "", ""
			msg = strings.ReplaceAll(msg, ue.URL, u.String())
		}
	}
	return msg
}

// RedactErr is redactErr for callers outside the package that log a weather
// or signals error (the trip brief runner).
func RedactErr(err error) string { return redactErr(err) }
