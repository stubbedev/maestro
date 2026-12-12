// Ports Preg::isMatch('{^https?://}i', $url), the check Composer makes in
// JsonFile, FileDownloader and HomeCommand for a URL fetched over HTTP.

package util

import "github.com/stubbedev/maestro/internal/php"

// IsHTTPURL reports whether url starts with http:// or https://, ignoring
// ASCII case.
func IsHTTPURL(url string) bool {
	return hasPrefixFold(url, "http://") || hasPrefixFold(url, "https://")
}

func hasPrefixFold(s, prefix string) bool {
	return php.Strncasecmp(s, prefix, len(prefix)) == 0
}
