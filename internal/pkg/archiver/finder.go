// Ports src/Composer/Package/Archiver/ArchivableFilesFinder.php, with the
// parts of Symfony Finder (5.4) it configures: in(), filter(),
// ignoreVCS(true), ignoreDotFiles(false) and sortByName().

package archiver

import (
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/stubbedev/maestro/internal/php"
	"github.com/stubbedev/maestro/internal/util"
	"github.com/stubbedev/maestro/internal/util/fspath"
)

// vcsPatterns is Finder::$vcsPatterns, the directories ignoreVCS(true)
// prunes wherever they are.
var vcsPatterns = []string{".svn", "_svn", "CVS", "_darcs", ".arch-params", ".monotone", ".bzr", ".git", ".hg"}

// linkedVCSPath matches a relative path inside one of the vcsPatterns
// directories, which a symbolic link must not bring into the archive.
var linkedVCSPath = php.MustCompile(`#/(?:\.svn|_svn|CVS|_darcs|\.arch-params|\.monotone|\.bzr|\.git|\.hg)(?:/|$)#`)

// File is one of the Symfony\Component\Finder\SplFileInfo objects
// ArchivableFilesFinder yields.
type File struct {
	// Pathname is getPathname(): the source directory joined with
	// RelativePathname (symbolic links are not resolved).
	Pathname string
	// RelativePathname is getRelativePathname().
	RelativePathname string
	// RealPath is getRealPath().
	RealPath string
	// IsDir is isDir() (true for a symbolic link to a directory).
	IsDir bool
}

// ArchivableFilesFinder ports ArchivableFilesFinder: the files that go
// into an archive of a directory, honouring .gitattributes export-ignore
// and composer.json's archive.exclude rules. Directories are only listed
// when they are empty.
type ArchivableFilesFinder struct {
	files []File
}

// NewArchivableFilesFinder ports ArchivableFilesFinder::__construct; the
// directory is walked here, where PHP walks it on the first iteration.
// excludes are Composer's own exclude rules; ignoreFilters drops them and
// .gitattributes.
//
// Errors are a *util.RuntimeError when sources has no real path, a
// *util.InvalidArgumentError (Symfony's DirectoryNotFoundException) when
// it is not a directory, a *util.UnexpectedValueError for unreadable
// directories (Symfony's AccessDeniedException is one), and the
// ErrorExceptions of reading .gitattributes or of a pattern that does not
// compile.
func NewArchivableFilesFinder(sources string, excludes []string, ignoreFilters bool) (*ArchivableFilesFinder, error) {
	sourcesRealPath, ok := php.Realpath(sources)
	if !ok {
		return nil, &util.RuntimeError{Message: `Could not realpath() the source directory "` + sources + `"`}
	}

	sources = fspath.NormalizePath(sourcesRealPath)

	var filters []excludeFilter

	if !ignoreFilters {
		gitFilter, err := NewGitExcludeFilter(sources)
		if err != nil {
			return nil, err
		}

		filters = []excludeFilter{gitFilter, NewComposerExcludeFilter(sources, excludes)}
	}

	files, err := findFiles(sources, func(f File, isLink bool) (bool, error) {
		realPath := fspath.NormalizePath(f.RealPath)
		if isLink && !strings.HasPrefix(realPath+"/", sources+"/") {
			return false, nil
		}

		relativePath := strings.TrimPrefix(realPath, sources)

		if isLink {
			inVCS, err := linkedVCSPath.IsMatch(relativePath)
			if err != nil {
				return false, err
			}

			if inVCS {
				return false, nil
			}
		}

		exclude := false

		for _, filter := range filters {
			var err error
			if exclude, err = filter.Filter(relativePath, exclude); err != nil {
				return false, err
			}
		}

		return !exclude, nil
	})
	if err != nil {
		return nil, err
	}

	// accept(): directories only when they are empty
	accepted := files[:0]

	for _, f := range files {
		if f.IsDir {
			empty, err := util.IsDirEmpty(f.Pathname)
			if err != nil {
				return nil, openDirError("FilesystemIterator", f.Pathname, err)
			}

			if !empty {
				continue
			}
		}

		accepted = append(accepted, f)
	}

	return &ArchivableFilesFinder{files: accepted}, nil
}

// Files returns the files in iteration order.
func (f *ArchivableFilesFinder) Files() []File { return f.files }

// findFiles iterates Finder::create()->in($dir)->ignoreVCS(true)
// ->ignoreDotFiles(false)->filter($filter)->sortByName(), where filter only
// sees files that have a real path.
func findFiles(dir string, filter func(f File, isLink bool) (bool, error)) ([]File, error) {
	if !php.IsDir(dir) {
		return nil, &util.InvalidArgumentError{Class: util.ClassDirectoryNotFound, Message: `The "` + dir + `" directory does not exist.`}
	}

	// Finder::normalizeDir and Symfony's RecursiveDirectoryIterator::current
	base := dir + "/"
	if dir == "/" {
		base = dir
	}

	var files []File

	var walk func(subPath string) error

	walk = func(subPath string) error {
		names, err := readDirNames(base + subPath)
		if err != nil {
			// Symfony's RecursiveDirectoryIterator::__construct calls the
			// SPL constructor at line 48, for the root (constructed by
			// Finder) and for subdirectories (by parent::getChildren());
			// getChildren() rethrows the latter as an AccessDeniedException
			// (line 127) with the SPL exception as its previous.
			inner := openDirError("RecursiveDirectoryIterator", strings.TrimSuffix(base+subPath, "/"), err)
			if subPath == "" {
				return inner
			}

			return &util.UnexpectedValueError{
				Class:   util.ClassAccessDenied,
				Message: inner.Error(),
				Prev:    inner,
			}
		}

		for _, name := range names {
			f := File{Pathname: base + subPath + name, RelativePathname: subPath + name}
			f.IsDir = php.IsDir(f.Pathname)

			// ExcludeDirectoryFilterIterator
			if f.IsDir && slices.Contains(vcsPatterns, name) {
				continue
			}

			fi, err := os.Lstat(f.Pathname)
			if err != nil {
				continue
			}

			isLink := fi.Mode()&fs.ModeSymlink != 0

			// CustomFilterIterator
			var ok bool
			if f.RealPath, ok = php.Realpath(f.Pathname); ok {
				keep, err := filter(f, isLink)
				if err != nil {
					return err
				}

				if keep {
					files = append(files, f)
				}
			}

			// RecursiveDirectoryIterator::hasChildren() does not follow
			// links
			if fi.IsDir() {
				if err := walk(f.RelativePathname + "/"); err != nil {
					return err
				}
			}
		}

		return nil
	}

	if err := walk(""); err != nil {
		return nil, err
	}

	// SortableIterator::SORT_BY_NAME compares the real paths with strcmp;
	// uasort is stable
	slices.SortStableFunc(files, func(a, b File) int { return strings.Compare(a.RealPath, b.RealPath) })

	return files, nil
}

// openDirError is the UnexpectedValueException a SPL directory iterator
// throws for a directory it cannot open.
func openDirError(class, dir string, err error) error {
	return &util.UnexpectedValueError{Message: class + "::__construct(" + dir + "): Failed to open directory: " + php.Strerror(err)}
}

// readDirNames lists a directory's names in readdir() order.
func readDirNames(dir string) ([]string, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}

	defer func() { _ = f.Close() }()

	return f.Readdirnames(-1)
}
