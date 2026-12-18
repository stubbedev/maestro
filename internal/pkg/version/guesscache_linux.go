// Ports nothing: see guesscache.go.

package version

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/stubbedev/maestro/internal/php"
	"github.com/stubbedev/maestro/internal/util/fsstate"
	"github.com/stubbedev/maestro/internal/util/vcs"
)

// gitLocationEnv are the variables that point git elsewhere than the
// repository findRepo finds above the checkout, or stop its search: with
// any of them set, guesses are not kept.
var gitLocationEnv = [...]string{
	"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR",
	"GIT_CEILING_DIRECTORIES", "GIT_DISCOVERY_ACROSS_FILESYSTEM",
}

// gitConfigEnv are the variables, besides git's own GIT_*, that decide
// which configuration files git reads and the language of what it prints.
var gitConfigEnv = [...]string{"HOME", "XDG_CONFIG_HOME", "LANG", "LC_ALL", "LC_MESSAGES"}

// commonGitFiles are the files of a repository's common directory git's
// answers to the guess depend on: the packed refs, the history's shallow
// and graft boundaries and the repository's configuration.
var commonGitFiles = [...]string{"packed-refs", "shallow", "config", "info/grafts"}

// worktreeGitFiles are the files of a worktree's own git directory (the
// common directory for the main worktree, worktrees/<id> in it for a
// linked one) git's answers depend on: what its HEAD is, which `git
// branch` reads of every worktree to mark the branches checked out
// elsewhere, its configuration, a reftable's list of tables, and where a
// linked worktree's checkout is (gitdir).
var worktreeGitFiles = [...]string{"HEAD", "config.worktree", "reftable/tables.list", "gitdir"}

// repoState adds to k everything git's answers to the guess in the
// checkout at dir, a real path, depend on: the git binary, the
// environment it reads, its global and system configuration files, the
// owners of dir, of the checkout's top directory and of its git
// directory (git refuses a repository of another), and the files and ref
// directories of the repository git finds above dir (findRepo): of its
// common directory, of every worktree's git directory, and for a linked
// worktree of the .git file and of the git directory it names. Every ref
// update replaces a file (by rename), which changes its directory's
// identity, so the refs are known by their directories'. It reports
// whether every file it saw is old enough to be trusted (margin), and
// false for ok when guesses in dir are not kept: a variable of
// gitLocationEnv is set, the git binary is not keyed (vcs.KeyGitBinary),
// or findRepo finds no repository it can tell the files of.
func repoState(k *fsstate.KeyHash, dir string, now time.Time, margin fsstate.Margin) (trusted, ok bool) {
	for _, name := range gitLocationEnv {
		if _, set := os.LookupEnv(name); set {
			return false, false
		}
	}
	repo, ok := findRepo(dir)
	if !ok {
		return false, false
	}
	worktrees, ok := linkedWorktrees(repo.commonDir)
	if !ok || !vcs.KeyGitBinary(k, now, margin) {
		return false, false
	}

	k.String(dir)
	k.String(repo.gitDir)
	k.String(repo.commonDir)
	for _, path := range [...]string{dir, repo.top, repo.gitDir} {
		owner, ok := ownerOf(path)
		if !ok {
			return false, false
		}
		k.String(strconv.FormatUint(uint64(owner), 10))
	}
	k.String(strconv.Itoa(os.Geteuid()))

	for _, kv := range gitEnv() {
		k.String(kv)
	}

	trusted = true
	add := func(path string, id fsstate.ID, found bool) {
		k.String(path)
		if !found {
			k.String("absent")

			return
		}
		k.String("present")
		k.ID(id)
		trusted = trusted && id.Trusted(now, margin)
	}
	stat := func(path string) {
		id, found := fsstate.Stat(path)
		add(path, id, found)
	}
	statAll := func(dir string, names []string) {
		for _, name := range names {
			stat(filepath.Join(dir, filepath.FromSlash(name)))
		}
	}
	refs := func(gitDir string) {
		for _, path := range refDirs(filepath.Join(gitDir, "refs")) {
			id, found := fsstate.Lstat(path)
			add(path, id, found)
		}
	}

	for _, path := range configFiles() {
		stat(path)
	}
	statAll(repo.commonDir, commonGitFiles[:])
	statAll(repo.commonDir, worktreeGitFiles[:])
	refs(repo.commonDir)
	for _, worktree := range worktrees {
		statAll(worktree, worktreeGitFiles[:])
	}
	if repo.gitFile != "" {
		stat(repo.gitFile)
		stat(filepath.Join(repo.gitDir, "commondir"))
		statAll(repo.gitDir, worktreeGitFiles[:])
		refs(repo.gitDir)
	}

	return trusted, true
}

// gitEnv are the variables git reads, sorted, as the environment holds
// them once vcs.CleanEnv prepared it: the same before and after it ran.
func gitEnv() []string {
	vars := map[string]string{}
	for _, kv := range os.Environ() {
		name, value, _ := strings.Cut(kv, "=")
		vars[name] = value
	}
	maps.Copy(vars, vcs.CleanEnvValues())

	env := make([]string, 0, len(vars))
	for name, value := range vars {
		if (strings.HasPrefix(name, "GIT_") && !vcs.CleanEnvSets(name)) || slices.Contains(gitConfigEnv[:], name) {
			env = append(env, name+"="+value)
		}
	}
	slices.Sort(env)

	return env
}

// gitRepo is the repository git finds for a checkout directory.
type gitRepo struct {
	// top is the directory holding .git.
	top string
	// gitFile is top's .git file of a linked worktree, "" when .git is
	// the repository's directory.
	gitFile string
	// gitDir is the worktree's git directory: .git itself, or the real
	// path of the directory a linked worktree's .git file names.
	gitDir string
	// commonDir is the repository's common directory: gitDir, or the
	// real path of the directory gitDir's commondir file names.
	commonDir string
}

// findRepo returns the repository git finds for dir, a real path: the
// nearest .git in dir or above it, on dir's file system (git stops where
// the device changes, a btrfs subvolume's boundary included). That is a
// directory, or the .git file of a linked worktree, read as git reads it
// (read_gitfile_gently, get_common_dir_noenv): "gitdir: " and the git
// directory's path, relative to top or absolute, whose commondir file
// names the common directory the same way, relative to the git directory.
// ok is false for none, or for a .git that is neither: a symbolic link,
// or a .git file whose git directory has no commondir file (a
// submodule's, or one git is pointed at otherwise).
func findRepo(dir string) (repo gitRepo, ok bool) {
	dev, ok := deviceOf(dir)
	if !ok {
		return gitRepo{}, false
	}
	for d := dir; ; {
		gitPath := filepath.Join(d, ".git")
		if info, err := os.Lstat(gitPath); err == nil {
			switch {
			case info.IsDir():
				return gitRepo{top: d, gitDir: gitPath, commonDir: gitPath}, true
			case info.Mode().IsRegular():
				return linkedRepo(d, gitPath)
			}

			return gitRepo{}, false
		}
		parent := filepath.Dir(d)
		if parent == d {
			return gitRepo{}, false
		}
		if id, found := fsstate.Stat(parent); !found || id.Dev != dev {
			return gitRepo{}, false
		}
		d = parent
	}
}

// linkedRepo is findRepo's repository of the linked worktree at top, whose
// .git file is gitFile.
func linkedRepo(top, gitFile string) (gitRepo, bool) {
	gitDir, ok := readGitPointer(gitFile, "gitdir: ", top)
	if !ok {
		return gitRepo{}, false
	}
	commonDir, ok := readGitPointer(filepath.Join(gitDir, "commondir"), "", gitDir)
	if !ok {
		return gitRepo{}, false
	}

	return gitRepo{top: top, gitFile: gitFile, gitDir: gitDir, commonDir: commonDir}, true
}

// readGitPointer returns the real path of the directory the file at path
// names after prefix, as git reads it: its line endings trimmed, relative
// to base unless absolute.
func readGitPointer(path, prefix, base string) (string, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	target, ok := strings.CutPrefix(strings.TrimRight(string(data), "\r\n"), prefix)
	if !ok || target == "" {
		return "", false
	}
	if !filepath.IsAbs(target) {
		target = base + string(filepath.Separator) + target
	}
	real, err := php.EvalSymlinks(target)
	if err != nil {
		return "", false
	}
	if info, err := os.Stat(real); err != nil || !info.IsDir() {
		return "", false
	}

	return real, true
}

// linkedWorktrees are the git directories of the linked worktrees of the
// repository whose common directory is commonDir, in a stable order: every
// entry of its worktrees directory, as git lists them.
func linkedWorktrees(commonDir string) ([]string, bool) {
	root := filepath.Join(commonDir, "worktrees")
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, true
	}
	if err != nil {
		return nil, false
	}
	worktrees := make([]string, 0, len(entries))
	for _, e := range entries {
		worktrees = append(worktrees, filepath.Join(root, e.Name()))
	}

	return worktrees, true
}

// deviceOf is the device of the file at path.
func deviceOf(path string) (uint64, bool) {
	id, found := fsstate.Stat(path)

	return id.Dev, found
}

// ownerOf is the owner of the file at path.
func ownerOf(path string) (uint32, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}

	return st.Uid, true
}

// configFiles are the global and system configuration files git reads,
// as git finds them.
func configFiles() []string {
	var files []string
	if global, set := os.LookupEnv("GIT_CONFIG_GLOBAL"); set {
		files = append(files, global)
	} else {
		home := os.Getenv("HOME")
		xdg := os.Getenv("XDG_CONFIG_HOME")
		if xdg == "" {
			xdg = filepath.Join(home, ".config")
		}
		files = append(files, filepath.Join(home, ".gitconfig"), filepath.Join(xdg, "git", "config"))
	}
	if system, set := os.LookupEnv("GIT_CONFIG_SYSTEM"); set {
		return append(files, system)
	}

	return append(files, "/etc/gitconfig")
}

// refDirs are root and every directory below it, in a stable order.
func refDirs(root string) []string {
	dirs := []string{root}
	for i := 0; i < len(dirs); i++ {
		entries, err := os.ReadDir(dirs[i])
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				dirs = append(dirs, filepath.Join(dirs[i], e.Name()))
			}
		}
	}

	return dirs
}
