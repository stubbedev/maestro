package util

import "testing"

// TestIsHTTPURL checks IsHTTPURL against Preg::isMatch('{^https?://}i'):
// only ASCII letters fold, so a non-ASCII look-alike is no match.
func TestIsHTTPURL(t *testing.T) {
	for url, want := range map[string]bool{
		"http://example.org":  true,
		"HTTPS://example.org": true,
		"HtTp://":             true,
		"https://":            true,
		"http:/":              false,
		"":                    false,
		"ftp://example.org":   false,
		"httpſ://example.org": false,
		"git@github.com:a/b":  false,
		" http://example.org": false,
	} {
		if got := IsHTTPURL(url); got != want {
			t.Errorf("IsHTTPURL(%q) = %v, want %v", url, got, want)
		}
	}
}
