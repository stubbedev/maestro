package composerrepo

import (
	"maps"

	"github.com/stubbedev/maestro/internal/repository"
)

// InheritState implements repository.StateInheritor: a repository of the
// same URL passes on the metadata URLs it found fresh, read from the cache
// without a request when loaded again, and those it found missing.
func (r *ComposerRepository) InheritState(previous repository.RepositoryInterface) bool {
	prev, ok := previous.(*ComposerRepository)
	if !ok || prev.url != r.url {
		return false
	}
	maps.Copy(r.freshMetadataUrls, prev.freshMetadataUrls)
	maps.Copy(r.packagesNotFoundCache, prev.packagesNotFoundCache)

	return true
}
