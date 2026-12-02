// Ports nothing: GitHub API requests started ahead of time (deliberate
// deviation 3, speed).

package vcs

import (
	"github.com/stubbedev/maestro/internal/php"
	"github.com/stubbedev/maestro/internal/util/http"
)

// prefetchMetadata starts, without output, the API requests that reading
// the repository makes once its data is known: the root identifier's
// composer.json and commit, the first page of the tags and of the
// branches, and the funding files. VcsRepository makes them one after the
// other; started together, they cost about one round trip. The requests
// are then made as without this and take the prefetched responses; a
// guess that turns out unneeded costs a request.
func (d *GitHubDriver) prefetchMetadata() {
	p, ok := d.httpDownloader.(http.Prefetcher)
	if !ok {
		return
	}

	options := d.requestOptions()
	root := php.Urlencode(d.rootIdentifier)
	for _, url := range []string{
		d.repoAPIURL() + "/contents/composer.json?ref=" + root,
		d.repoAPIURL() + "/commits/" + root,
		d.repoAPIURL() + "/tags?per_page=100",
		d.repoAPIURL() + "/git/refs/heads?per_page=100",
	} {
		p.Prefetch(url, options)
	}

	if d.originURL != "github.com" {
		return
	}
	for _, url := range d.fundingFileURLs() {
		p.Prefetch(url, fundingFileOptions())
	}
}
