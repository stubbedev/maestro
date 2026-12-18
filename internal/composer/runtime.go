package composer

import (
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/stubbedev/maestro/internal/eventdispatcher"
	"github.com/stubbedev/maestro/internal/php"
	"github.com/stubbedev/maestro/internal/platform"
	"github.com/stubbedev/maestro/internal/repository"
	"github.com/stubbedev/maestro/internal/resolver"
	"github.com/stubbedev/maestro/internal/util"
	"github.com/stubbedev/maestro/internal/util/http"
)

// Runtime is the state Composer keeps in process-wide statics, and the PHP
// its process is considered to run on: Composer::$runningCommand and
// $runningOperation, PlatformRepository::$lastSeenPlatformPhp, whether
// InstalledVersions was loaded, the frame stack the plugin runtime reports
// to debug_backtrace() (docs/PLUGINS.md §5.12), and the platform detector.
//
// There is one Runtime per maestro process (cmd/maestro creates it); nested
// Composer, Installer and Application runs share it, as PHP statics are
// shared. It implements http.Runtime. Its methods may be called
// concurrently.
type Runtime struct {
	clientVersion string
	detector      *platform.Detector
	getenv        func(string) (string, bool)

	view sync.Once
	snap *platform.Snapshot
	skip string
	err  error

	fetching atomic.Bool

	mu                      sync.Mutex
	runningCommand          *string
	runningOperation        *string
	platformPHPVersion      string
	installedVersionsLoaded bool
	installedVersions       func() *php.Array
	frames                  []Frame

	// installedVersionsSink receives the installed.php data whenever
	// FilesystemRepository::write reloads InstalledVersions (the plugin
	// runtime's copy of the class), with the repository's directory (the
	// class's selfDir); nil without a plugin runtime.
	installedVersionsSink func(versions *php.Array, repoDir string)
}

// Frame is an entry of the frame stack: a method call Composer would have
// on its PHP call stack (the Application's doRun(), the running command's
// methods, the Installer's run(), the plugin manager's loading) with its
// object and arguments. Function names it as PHP's backtrace does
// ("Composer\Installer->run").
type Frame struct {
	Function string
	Object   any
	Args     []any
}

// NewRuntime returns the runtime of a process. clientVersion is maestro's
// own version (the User-Agent's client part). detector finds the php
// Composer would run on; it is started right away, so that its probe
// overlaps loading. A nil detector is platform.NewDetector().
func NewRuntime(clientVersion string, detector *platform.Detector) *Runtime {
	if detector == nil {
		detector = platform.NewDetector()
	}
	detector.Start()

	return &Runtime{clientVersion: clientVersion, detector: detector, getenv: os.LookupEnv}
}

// Detector returns the platform detector.
func (r *Runtime) Detector() *platform.Detector { return r.detector }

// ComposerView returns the PHP as Composer's own process sees it
// (platform.Snapshot.ComposerView: bin/composer's xdebug restart and ini
// changes applied), with XdebugHandler::getSkippedVersion(). Without php it
// returns a *platform.PHPNotFoundError.
func (r *Runtime) ComposerView() (*platform.Snapshot, string, error) {
	r.view.Do(func() {
		snap, err := r.detector.Snapshot()
		if err != nil {
			r.err = err

			return
		}
		r.snap, r.skip = snap.ComposerView(r.getenv)
	})

	return r.snap, r.skip, r.err
}

// IniGet is ini_get($name) in Composer's own process (its ComposerView);
// ok false (PHP's false) for an unknown setting or without php.
func (r *Runtime) IniGet(name string) (string, bool) {
	view, _, err := r.ComposerView()
	if err != nil || view == nil {
		return "", false
	}

	return view.IniGet(name)
}

// DefaultTimezone is date_default_timezone_get() in Composer's process
// (platform.Snapshot.DefaultTimezone); UTC without php.
func (r *Runtime) DefaultTimezone() *time.Location {
	view, _, err := r.ComposerView()
	if err != nil {
		return time.UTC
	}

	return view.DefaultTimezone()
}

// InstallProcessGlobals makes this runtime's php the source of the
// process-wide PHP state lower packages read: ini_get() for
// composer/ca-bundle's CA search (http.SetIniSource), the default time
// zone of date() (php.SetDefaultTimezone) and curl_version() of its
// libcurl (http.SetCurlInfo: encodings, TLS library). They are read
// lazily, so the php probe is waited for only when they are used.
func (r *Runtime) InstallProcessGlobals() {
	http.SetIniSource(r.IniGet)
	php.SetDefaultTimezone(r.DefaultTimezone)
	http.SetCurlInfo(sync.OnceValues(r.CurlInfo))
}

// CurlInfo is curl_version() of the php Composer runs on; ok false without
// php or its curl extension.
func (r *Runtime) CurlInfo() (http.CurlInfo, bool) {
	view, _, err := r.ComposerView()
	if err != nil || view == nil {
		return http.CurlInfo{}, false
	}

	v, err := platform.NewRuntime(view).Invoke(platform.Func("curl_version"))

	version, ok := v.(*php.Array)
	if err != nil || !ok {
		return http.CurlInfo{}, false
	}

	str := func(key string) string {
		s, _ := version.Get(key)
		if s == nil {
			return ""
		}

		return php.ToString(s)
	}

	features, _ := version.Get("features")

	return http.CurlInfo{Version: str("version"), Features: php.ToInt(features), SSLVersion: str("ssl_version")}, true
}

// PlatformOptions returns the collaborators of a PlatformRepository for
// this process (new PlatformRepository($packages, $overrides) in PHP): the
// Runtime is nil without php.
func (r *Runtime) PlatformOptions(process platform.HhvmExecutor) (repository.PlatformOptions, error) {
	var opts repository.PlatformOptions
	view, skipped, err := r.ComposerView()
	if err != nil && !platformNotFound(err) {
		return opts, err
	}
	if view != nil {
		opts.Runtime = platform.NewRuntime(view)
		opts.SkippedXdebugVersion = skipped
	}
	if process != nil {
		opts.HhvmDetector = platform.NewHhvmDetector(util.NewExecutableFinder(), process)
	}

	return opts, nil
}

func platformNotFound(err error) bool {
	_, ok := err.(*platform.PHPNotFoundError) //nolint:errorlint // the detector returns it unwrapped

	return ok
}

// PlatformPHP returns the PHP the event dispatcher runs `@php` scripts with.
func (r *Runtime) PlatformPHP() *eventdispatcher.PlatformPHP {
	return &eventdispatcher.PlatformPHP{
		View: func() (*platform.Snapshot, error) {
			view, _, err := r.ComposerView()

			return view, err
		},
		Probed: r.detector.Snapshot,
	}
}

// Environment returns what the solver's problem messages read from the PHP
// running Composer (extension_loaded(), IniHelper::getAll()).
func (r *Runtime) Environment() resolver.Environment { return environment{r} }

type environment struct{ r *Runtime }

func (e environment) ExtensionLoaded(name string) bool {
	view, _, err := e.r.ComposerView()
	if err != nil || view == nil {
		return false
	}
	for _, ext := range view.Extensions {
		if php.Strcasecmp(ext.Name, name) == 0 {
			return true
		}
	}

	return false
}

func (e environment) IniFiles() []string {
	return util.IniGetAll(func() []string {
		view, _, err := e.r.ComposerView()
		if err != nil || view == nil {
			return nil
		}

		return view.IniFiles()
	})
}

// nullable returns PHP's `($s === null || $s === ”) ? null : $s`.
func nullable(s string, ok bool) *string {
	if !ok || s == "" {
		return nil
	}

	return &s
}

func deref(s *string) (string, bool) {
	if s == nil {
		return "", false
	}

	return *s, true
}

// SetFetching tells whether the command about to run talks to the
// repositories on most runs (install, update, ...): the project's Composer
// is then created with connections to its https repositories being opened
// (deliberate deviation 3).
func (r *Runtime) SetFetching(fetching bool) { r.fetching.Store(fetching) }

// Fetching is what SetFetching last set.
func (r *Runtime) Fetching() bool { return r.fetching.Load() }

// SetRunningCommand ports Composer::setRunningCommand: ok false (or "") is
// null. A new outer command resets the running operation.
func (r *Runtime) SetRunningCommand(command string, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runningCommand = nullable(command, ok)
	r.runningOperation = nil
}

// RunningCommand ports Composer::getRunningCommand.
func (r *Runtime) RunningCommand() (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	return deref(r.runningCommand)
}

// SetRunningOperation ports Composer::setRunningOperation.
func (r *Runtime) SetRunningOperation(operation string, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runningOperation = nullable(operation, ok)
}

// RunningOperation ports Composer::getRunningOperation.
func (r *Runtime) RunningOperation() (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	return deref(r.runningOperation)
}

// PHPVersion implements http.Runtime: PHP_VERSION of the php Composer
// would run on, "" without php.
func (r *Runtime) PHPVersion() string {
	view, _, err := r.ComposerView()
	if err != nil || view == nil {
		return ""
	}

	return view.Version
}

// SetPlatformPHPVersion records PlatformRepository::$lastSeenPlatformPhp
// (getPlatformPhpVersion), "" for null.
func (r *Runtime) SetPlatformPHPVersion(version string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.platformPHPVersion = version
}

// PlatformPHPVersion implements http.Runtime.
func (r *Runtime) PlatformPHPVersion() string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.platformPHPVersion
}

// ClientVersion implements http.Runtime.
func (r *Runtime) ClientVersion() string { return r.clientVersion }

// MarkInstalledVersionsLoaded records that Composer\InstalledVersions was
// loaded (class_exists('Composer\InstalledVersions', false) in
// Factory::createComposer) and reports whether it already was.
func (r *Runtime) MarkInstalledVersionsLoaded() (alreadyLoaded bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	alreadyLoaded = r.installedVersionsLoaded
	r.installedVersionsLoaded = true

	return alreadyLoaded
}

// SetInstalledVersions records the data Factory::createComposer loads
// into Composer\InstalledVersions (safelyLoadInstalledVersions), for the
// plugin runtime to hand to PHP once it starts.
func (r *Runtime) SetInstalledVersions(data *php.Array) {
	r.SetInstalledVersionsFunc(func() *php.Array { return data })
}

// SetInstalledVersionsFunc is SetInstalledVersions with the data load
// computes, once, when the plugin runtime first asks for it.
func (r *Runtime) SetInstalledVersionsFunc(load func() *php.Array) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.installedVersions = sync.OnceValue(load)
}

// InstalledVersions returns the data SetInstalledVersions recorded (nil
// for none).
func (r *Runtime) InstalledVersions() *php.Array {
	r.mu.Lock()
	load := r.installedVersions
	r.mu.Unlock()
	if load == nil {
		return nil
	}

	return load()
}

// SetInstalledVersionsSink sets the function the local repositories created
// from now on hand their installed.php data to when they write it
// (FilesystemRepository::write reloading InstalledVersions), with the
// directory of the repository's file (vendor/composer), which Composer
// sets as InstalledVersions' selfDir.
func (r *Runtime) SetInstalledVersionsSink(sink func(versions *php.Array, repoDir string)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.installedVersionsSink = sink
}

// PushFrame pushes a frame on the stack the plugin runtime reports to
// debug_backtrace(): the call of function on object with args; PopFrame
// removes it.
func (r *Runtime) PushFrame(function string, object any, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.frames = append(r.frames, Frame{Function: function, Object: object, Args: args})
}

// PopFrame removes the innermost frame.
func (r *Runtime) PopFrame() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n := len(r.frames); n > 0 {
		r.frames = r.frames[:n-1]
	}
}

// Frames returns the frames, outermost first.
func (r *Runtime) Frames() []Frame {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]Frame(nil), r.frames...)
}

var _ http.Runtime = (*Runtime)(nil)
