// Ports Preg::isMatch('{^https?://}i', $url), the check Composer makes in
// JsonFile, FileDownloader and HomeCommand for a URL fetched over HTTP.

package util

import "strings"

// IsHTTPURL reports whether url starts with http:// or https://, ignoring
// ASCII case.
func IsHTTPURL(url string) bool {
	return hasPrefixFold(url, "http://") || hasPrefixFold(url, "https://")
}

func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}
