//go:build linux

package vcs

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stubbedev/maestro/internal/console"
	mio "github.com/stubbedev/maestro/internal/io"
	"github.com/stubbedev/maestro/internal/php"
	"github.com/stubbedev/maestro/internal/pkg"
	"github.com/stubbedev/maestro/internal/store"
)

// gitTree lists a work tree for comparison: path -> mode and content,
// leaving out the files a store import fixes up.
func gitTree(t *testing.T, root string) map[string]string {
	t.Helper()

	tree := map[string]string{}

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		rel, _ := filepath.Rel(root, path)
		if rel == ".git/index" || strings.HasPrefix(rel, ".git/logs/") {
			return nil
		}

		info, err := d.Info()
		if err != nil {
			return err
		}

		v := info.Mode().String()

		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}

			v += " -> " + target
		case info.Mode().IsRegular():
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}

			v += " " + string(data)
		}

		tree[rel] = v

		return nil
	})
	noError(t, err)

	return tree
}

func TestGitIntegration_StoreBackedInstall(t *testing.T) {
	gitEnv(t)

	work := t.TempDir()
	t.Chdir(work)

	up := newUpstream(t, filepath.Join(work, "upstream.git"))
	noError(t, os.MkdirAll(filepath.Join(up.dir, "lib", "sub"), 0o755))
	writeFile(t, filepath.Join(up.dir, "lib", "sub", "c.php"), "<?php\n")
	noError(t, os.WriteFile(filepath.Join(up.dir, "run"), []byte("#!/bin/sh\n"), 0o755))
	noError(t, os.Symlink("a.txt", filepath.Join(up.dir, "link")))
	git(t, up.dir, "add", ".")
	git(t, up.dir, "commit", "-q", "-m", "third")
	git(t, up.dir, "tag", "1.1.0")
	v3 := git(t, up.dir, "rev-parse", "HEAD")

	st, err := store.Open(filepath.Join(t.TempDir(), "store"), nil)
	noError(t, err)

	cacheDir := filepath.Join(t.TempDir(), "vcs")
	newDownloader := func() (*GitDownloader, *mio.BufferIO) {
		buffer := bufferIO(t, 0)
		d := realGitDownloader(t, buffer, "cache-vcs-dir", cacheDir)
		d.store = st

		return d, buffer
	}

	p := sourcePackage("1.1.0.0", "1.1.0", v3, "upstream.git")

	// a miss clones with git and stores the checkout
	d, _ := newDownloader()
	first := filepath.Join(work, "vendor1", "pkg")
	noError(t, run(installSteps(d, p, first)...))

	mirror := filepath.Join(cacheDir, "upstream.git") + "/"

	id, bypass := d.gitStoreKey(p, "upstream.git", mirror, first)
	if bypass != nil {
		t.Fatalf("store bypassed: %v", bypass)
	}

	// the key covers the target filesystem's traits (a checkout cloned
	// onto vfat holds core.filemode=false, core.symlinks=false, ...)
	probe := probeFSTraits
	probeFSTraits = func(string) (string, error) { return "false false true false", nil }

	if other, bypass := d.gitStoreKey(p, "upstream.git", mirror, first); bypass != nil || other == id {
		t.Errorf("key ignores the filesystem traits: %v %x", bypass, other)
	}

	probeFSTraits = probe

	if _, err := st.LookupNamed(id); err != nil {
		t.Fatalf("checkout not stored: %v", err)
	}

	// a hit imports it
	d, buffer := newDownloader()
	second := filepath.Join(work, "vendor2", "pkg")
	before := time.Now().Unix()

	noError(t, run(installSteps(d, p, second)...))

	if out := php.NormalizeEOL(buffer.Output()); !strings.Contains(out, "Cloning "+v3[:10]+" from cache") {
		t.Fatalf("output %q", out)
	}

	// imported files carry their store object's stamp, cloned ones today
	if info, err := os.Stat(filepath.Join(second, "a.txt")); err != nil || info.ModTime().Year() > 2010 {
		t.Fatalf("a.txt not imported from the store: %v %v", info, err)
	}

	if a, b := gitTree(t, first), gitTree(t, second); len(a) != len(b) {
		t.Fatalf("trees differ: %d and %d entries", len(a), len(b))
	} else {
		for path, v := range a {
			if b[path] != v {
				t.Errorf("%s: %.80q, want %.80q", path, b[path], v)
			}
		}
	}

	for _, args := range [][]string{
		{"rev-parse", "HEAD"},
		{"rev-parse", "--abbrev-ref", "HEAD"},
		{"remote", "-v"},
		{"status", "--porcelain"},
		{"ls-files", "-s"},
	} {
		if a, b := git(t, first, args...), git(t, second, args...); a != b {
			t.Errorf("git %v: %q, want %q", args, b, a)
		}
	}

	// the index matches the work tree without a refresh
	if out := git(t, second, "diff-files"); out != "" {
		t.Errorf("diff-files: %q", out)
	}

	// reflogs: the same entries, stamped now
	reflog := readFile(t, filepath.Join(second, ".git", "logs", "HEAD"))
	want := readFile(t, filepath.Join(first, ".git", "logs", "HEAD"))

	if strip := func(s string) string {
		var b strings.Builder

		for line := range strings.SplitSeq(s, "\n") {
			head, tail, _ := strings.Cut(line, "\t")
			if i := strings.LastIndexByte(head, '>'); i >= 0 {
				head = head[:i]
			}

			b.WriteString(head + "\t" + tail + "\n")
		}

		return b.String()
	}; strip(reflog) != strip(want) {
		t.Errorf("reflog %q, want %q", reflog, want)
	}

	for line := range strings.SplitSeq(strings.TrimSpace(reflog), "\n") {
		head, _, _ := strings.Cut(line, "\t")
		fields := strings.Fields(head)

		if ts, err := strconv.ParseInt(fields[len(fields)-2], 10, 64); err != nil || ts < before {
			t.Errorf("reflog time %s before %d", fields[len(fields)-2], before)
		}
	}
}

func TestGitHostFSMonitor(t *testing.T) {
	cases := []struct {
		name     string
		global   string
		env      []string
		bypassed bool
	}{
		{name: "unset"},
		{name: "env false", env: []string{"false"}},
		{name: "env zero", env: []string{"0"}},
		{name: "env empty", env: []string{""}},
		{name: "env off", env: []string{"OFF"}},
		{name: "env true", env: []string{"true"}, bypassed: true},
		{name: "env hook", env: []string{"/usr/bin/fsmonitor-hook"}, bypassed: true},
		{name: "env last wins off", env: []string{"true", "false"}},
		{name: "env last wins on", env: []string{"false", "1"}, bypassed: true},
		{name: "global implicit true", global: "[core]\n\tfsmonitor\n", bypassed: true},
		{name: "global true env false", global: "[core]\n\tfsmonitor = true\n", env: []string{"false"}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gitEnv(t)

			if c.global != "" {
				writeFile(t, filepath.Join(os.Getenv("HOME"), ".gitconfig"), c.global)
			}

			t.Setenv("GIT_CONFIG_COUNT", strconv.Itoa(len(c.env)))

			for i, value := range c.env {
				t.Setenv("GIT_CONFIG_KEY_"+strconv.Itoa(i), "core.fsmonitor")
				t.Setenv("GIT_CONFIG_VALUE_"+strconv.Itoa(i), value)
			}

			mirror := t.TempDir()
			git(t, mirror, "init", "-q", "--bare")

			d := realGitDownloader(t, bufferIO(t, 0))

			got := d.host(mirror).bypass
			if (got != nil) != c.bypassed || (got != nil && got.reason != bypassFSMonitor) {
				t.Fatalf("bypass %v, want bypassed %v by %s", got, c.bypassed, bypassFSMonitor)
			}
		})
	}
}

func TestGitStoreKeyBypassReasons(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(t *testing.T, d *GitDownloader, mirror, path *string)
		reason storeBypassReason
		detail string
		err    bool
	}{
		{
			name:   "template dir in the environment",
			setup:  func(t *testing.T, _ *GitDownloader, _, _ *string) { t.Setenv("GIT_TEMPLATE_DIR", t.TempDir()) },
			reason: bypassEnv,
			detail: "GIT_TEMPLATE_DIR",
		},
		{
			name:   "committer date in the environment",
			setup:  func(t *testing.T, _ *GitDownloader, _, _ *string) { t.Setenv("GIT_COMMITTER_DATE", "@0 +0000") },
			reason: bypassEnv,
			detail: "GIT_COMMITTER_DATE",
		},
		{
			name: "unrecognized git version",
			setup: func(t *testing.T, _ *GitDownloader, _, _ *string) {
				bin := t.TempDir()
				noError(t, os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\necho not git\n"), 0o755))
				t.Setenv("PATH", bin)
			},
			reason: bypassGitVersion,
		},
		{
			name: "git not in PATH",
			setup: func(t *testing.T, _ *GitDownloader, _, _ *string) {
				initGitVersion(t, "2.40.0")
				t.Setenv("PATH", t.TempDir())
			},
			reason: bypassGitBinary,
			err:    true,
		},
		{
			name: "git binary unreadable",
			setup: func(t *testing.T, _ *GitDownloader, _, _ *string) {
				replace(t, &statGitBinary, func(name string) (fs.FileInfo, error) {
					return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrPermission}
				})
			},
			reason: bypassGitStat,
			err:    true,
		},
		{
			name: "hostname unknown",
			setup: func(t *testing.T, _ *GitDownloader, _, _ *string) {
				replace(t, &hostname, func() (string, error) { return "", errors.New("no hostname") })
			},
			reason: bypassHostname,
			err:    true,
		},
		{
			name: "git config fails",
			setup: func(t *testing.T, _ *GitDownloader, mirror, _ *string) {
				*mirror = filepath.Join(t.TempDir(), "missing")
			},
			reason: bypassGitConfig,
			err:    true,
		},
		{
			name:   "hooks path configured",
			setup:  func(t *testing.T, _ *GitDownloader, _, _ *string) { gitConfigEnv(t, "core.hooksPath", "/hooks") },
			reason: bypassConfigKey,
			detail: "core.hookspath (command line:)",
		},
		{
			name: "filter configured",
			setup: func(t *testing.T, _ *GitDownloader, _, _ *string) {
				gitConfigEnv(t, "filter.lfs.clean", "git-lfs clean")
			},
			reason: bypassConfigKey,
			detail: "filter.lfs.clean (command line:)",
		},
		{
			name:   "fsmonitor enabled",
			setup:  func(t *testing.T, _ *GitDownloader, _, _ *string) { gitConfigEnv(t, "core.fsmonitor", "true") },
			reason: bypassFSMonitor,
		},
		{
			name: "filesystem probe fails",
			setup: func(t *testing.T, _ *GitDownloader, _, path *string) {
				*path = filepath.Join(t.TempDir(), "missing")
			},
			reason: bypassFSProbe,
			err:    true,
		},
		{
			name: "mirror unreadable",
			setup: func(t *testing.T, d *GitDownloader, mirror, _ *string) {
				_ = d.host(*mirror)

				noError(t, os.Remove(filepath.Join(*mirror, "HEAD")))
				noError(t, os.Mkdir(filepath.Join(*mirror, "HEAD"), 0o755))
			},
			reason: bypassMirrorState,
			err:    true,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gitEnv(t)

			mirror := t.TempDir()
			git(t, mirror, "init", "-q", "--bare")

			path := t.TempDir()
			buffer := bufferIO(t, 0)
			d := realGitDownloader(t, buffer)

			c.setup(t, d, &mirror, &path)

			_, bypass := d.gitStoreKey(sourcePackage("1.0.0.0", "1.0.0", "", "upstream.git"), "upstream.git", mirror, path)
			if bypass == nil {
				t.Fatal("store not bypassed")
			}

			if bypass.reason != c.reason || (c.detail != "" && bypass.detail != c.detail) || (bypass.err != nil) != c.err {
				t.Fatalf("bypass %#v (%v), want %s %q, error %v", bypass, bypass, c.reason, c.detail, c.err)
			}
		})
	}
}

func TestGitDownloaderLogsStoreBypass(t *testing.T) {
	gitEnv(t)

	work := t.TempDir()
	t.Chdir(work)

	up := newUpstream(t, filepath.Join(work, "upstream.git"))

	st, err := store.Open(filepath.Join(t.TempDir(), "store"), nil)
	noError(t, err)

	cacheDir := filepath.Join(t.TempDir(), "vcs")
	p := sourcePackage("1.0.0.0", "1.0.0", up.v1, "upstream.git")

	for i, verbosity := range []console.Verbosity{console.VerbosityVeryVerbose, console.VerbosityDebug} {
		t.Setenv("GIT_TEMPLATE_DIR", t.TempDir())

		buffer := bufferIO(t, verbosity)
		d := realGitDownloader(t, buffer, "cache-vcs-dir", cacheDir)
		d.store = st

		noError(t, run(installSteps(d, p, filepath.Join(work, "vendor"+strconv.Itoa(i), "pkg"))...))

		logged := strings.Contains(php.NormalizeEOL(buffer.Output()), "Not using the package store for dummy/pkg: the environment sets GIT_TEMPLATE_DIR\n")
		if logged != (verbosity == console.VerbosityDebug) {
			t.Errorf("verbosity %d: bypass logged %v:\n%s", verbosity, logged, buffer.Output())
		}
	}
}

func TestGitStoreEligibility(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pkg")

	cases := []struct {
		name   string
		setup  func(d *GitDownloader, p *pkg.CompletePackage)
		reason storeBypassReason
		detail string
	}{
		{
			name:   "no store",
			setup:  func(d *GitDownloader, _ *pkg.CompletePackage) { d.store = nil },
			reason: bypassNoStore,
		},
		{
			name: "single use clone",
			setup: func(_ *GitDownloader, p *pkg.CompletePackage) {
				p.SetTransportOptions(php.ArrayOf("git", php.ArrayOf("single_use_clone", true)))
			},
			reason: bypassSingleUseClone,
		},
		{
			name:   "discarded changes",
			setup:  func(d *GitDownloader, _ *pkg.CompletePackage) { d.hasDiscardedChanges[path] = true },
			reason: bypassDiscardedChanges,
			detail: path,
		},
		{
			name:   "stashed changes",
			setup:  func(d *GitDownloader, _ *pkg.CompletePackage) { d.hasStashedChanges[path] = true },
			reason: bypassStashedChanges,
			detail: path,
		},
	}

	st, err := store.Open(filepath.Join(t.TempDir(), "store"), nil)
	noError(t, err)

	t.Run("eligible", func(t *testing.T) {
		d := realGitDownloader(t, bufferIO(t, 0))
		d.store = st

		if bypass := d.storeEligibility(sourcePackage("1.0.0.0", "1.0.0", "", "upstream.git"), path); bypass != nil {
			t.Fatalf("bypass %v, want none", bypass)
		}
	})

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := realGitDownloader(t, bufferIO(t, 0))
			d.store = st
			p := sourcePackage("1.0.0.0", "1.0.0", "", "upstream.git")

			c.setup(d, p)

			bypass := d.storeEligibility(p, path)
			if bypass == nil || bypass.reason != c.reason || bypass.detail != c.detail || bypass.err != nil {
				t.Fatalf("bypass %#v (%v), want %s %q", bypass, bypass, c.reason, c.detail)
			}
		})
	}
}

func TestGitDownloaderLogsStoreIneligibility(t *testing.T) {
	gitEnv(t)

	work := t.TempDir()
	t.Chdir(work)

	up := newUpstream(t, filepath.Join(work, "upstream.git"))

	buffer := bufferIO(t, console.VerbosityDebug)
	d := realGitDownloader(t, buffer, "cache-vcs-dir", filepath.Join(t.TempDir(), "vcs"))

	noError(t, run(installSteps(d, sourcePackage("1.0.0.0", "1.0.0", up.v1, "upstream.git"), filepath.Join(work, "vendor", "pkg"))...))

	if out := php.NormalizeEOL(buffer.Output()); !strings.Contains(out, "Not using the package store for dummy/pkg: no package store is configured\n") {
		t.Errorf("ineligibility not logged:\n%s", out)
	}
}

// replace sets *target to value for the duration of the test.
func replace[T any](t *testing.T, target *T, value T) {
	t.Helper()

	old := *target
	*target = value

	t.Cleanup(func() { *target = old })
}

// gitConfigEnv sets the git configuration key to value through the
// environment (GIT_CONFIG_COUNT).
func gitConfigEnv(t *testing.T, key, value string) {
	t.Helper()

	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", key)
	t.Setenv("GIT_CONFIG_VALUE_0", value)
}

func TestProbeFSTraits(t *testing.T) {
	gitEnv(t)

	dir := t.TempDir()

	traits, err := probeFSTraits(dir)
	noError(t, err)

	// what git init writes into .git/config on the same directory
	git(t, dir, "init", "-q", "repo")

	want := []string{"true", "true", "false", "false"}
	for i, key := range []string{"core.filemode", "core.symlinks", "core.ignorecase", "core.precomposeunicode"} {
		if out, _ := exec.Command("git", "-C", filepath.Join(dir, "repo"), "config", "--bool", key).Output(); len(out) > 0 { //nolint:noctx // test
			want[i] = strings.TrimSpace(string(out))
		}
	}

	if got := strings.Join(want, " "); traits != got {
		t.Errorf("traits %q, git init says %q", traits, got)
	}

	// the scratch directory is gone
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Errorf("probe left %v %v", entries, err)
	}
}

// staleWorkTree is a work tree whose index holds other stat data than its
// files, as an imported checkout's does: a repository in a subdirectory
// tree copied with cp -a, its files dated 2001 (so that no entry is racily
// clean). configure runs before the copy.
func staleWorkTree(t *testing.T, configure ...[]string) string {
	t.Helper()

	repo := filepath.Join(t.TempDir(), "repo")
	noError(t, os.MkdirAll(filepath.Join(repo, "src", "deep", "er"), 0o755))
	writeFile(t, filepath.Join(repo, "a.txt"), "a\n")
	writeFile(t, filepath.Join(repo, "src", "deep", "er", "b.php"), "<?php\n")
	writeFile(t, filepath.Join(repo, "src", "deep", "er", "c.php"), "<?php // c\n")
	writeFile(t, filepath.Join(repo, "src", "deep", "d.php"), "<?php // d\n")
	noError(t, os.Symlink("a.txt", filepath.Join(repo, "link")))
	git(t, repo, "init", "-q")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "c")

	for _, args := range configure {
		git(t, repo, args...)
	}

	copied := filepath.Join(t.TempDir(), "copy")

	if out, err := exec.Command("cp", "-a", repo, copied).CombinedOutput(); err != nil {
		t.Fatalf("cp: %v %s", err, out)
	}

	old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)

	for _, rel := range []string{"a.txt", "src/deep/er/b.php", "src/deep/er/c.php", "src/deep/d.php"} {
		noError(t, os.Chtimes(filepath.Join(copied, rel), old, old))
	}

	return copied
}

func TestRefreshIndexMatchesGit(t *testing.T) {
	gitEnv(t)

	for name, configure := range map[string][][]string{
		"v2":          nil,
		"v4":          {{"update-index", "--index-version", "4"}},
		"v4 skipHash": {{"config", "index.skipHash", "true"}, {"update-index", "--index-version", "4"}},
		// what clone and reset write under a global feature.manyFiles:
		// v4, skipHash and an empty untracked cache whose ident names the
		// original work tree, not the copy
		"manyFiles":      {{"config", "feature.manyFiles", "true"}, {"reset", "-q", "--hard"}},
		"untrackedCache": {{"config", "core.untrackedCache", "true"}, {"reset", "-q", "--hard"}},
	} {
		t.Run(name, func(t *testing.T) {
			tree := staleWorkTree(t, configure...)
			index := filepath.Join(tree, ".git", "index")
			stale, err := os.ReadFile(index)
			noError(t, err)

			if git(t, tree, "diff-files", "--name-only") == "" {
				t.Fatal("the index is not stale")
			}

			if want := len(configure) == 2 && configure[1][0] == "reset"; bytes.Contains(stale, []byte("UNTR")) != want {
				t.Fatalf("untracked cache in the index: %v", !want)
			}

			noError(t, refreshIndex(tree))

			ours, err := os.ReadFile(index)
			noError(t, err)

			if out := git(t, tree, "diff-files"); out != "" {
				t.Errorf("diff-files after refreshIndex: %q", out)
			}

			noError(t, os.WriteFile(index, stale, 0o644))
			git(t, tree, "update-index", "-q", "--refresh")

			theirs, err := os.ReadFile(index)
			noError(t, err)

			if !bytes.Equal(ours, theirs) {
				t.Errorf("index differs from git's refresh (%d and %d bytes)", len(ours), len(theirs))
			}
		})
	}
}

func TestRefreshIndexFallsBack(t *testing.T) {
	gitEnv(t)

	for name, configure := range map[string][][]string{
		"skip-worktree": {{"update-index", "--skip-worktree", "a.txt"}},
		// git status fills the untracked cache
		"populated untracked cache": {{"config", "core.untrackedCache", "true"}, {"status", "--porcelain"}},
	} {
		tree := staleWorkTree(t, configure...)

		if err := refreshIndex(tree); !errors.Is(err, errIndexFallback) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestRestampReflog(t *testing.T) {
	in := "0000 1111 A U Thor <a@b> 1700000000 +0200\tclone: from /x\n1111 2222 A U Thor <a@b> 1700000001 +0200\n"
	want := "0000 1111 A U Thor <a@b> 42 -0100\tclone: from /x\n1111 2222 A U Thor <a@b> 42 -0100\n"

	got, err := restampReflog([]byte(in), []byte("42 -0100"))
	noError(t, err)

	if string(got) != want {
		t.Fatalf("got %q", got)
	}

	if _, err := restampReflog([]byte("garbage\n"), []byte("42 -0100")); err == nil {
		t.Fatal("garbage accepted")
	}
}
