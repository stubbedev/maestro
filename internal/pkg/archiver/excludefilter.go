// Ports src/Composer/Package/Archiver/BaseExcludeFilter.php,
// ComposerExcludeFilter.php and GitExcludeFilter.php.

package archiver

import (
	"bytes"
	"errors"
	"maps"
	"os"
	"strings"
	"syscall"

	"github.com/stubbedev/maestro/internal/php"
	"github.com/stubbedev/maestro/internal/util"
)

// ExcludePattern is one of BaseExcludeFilter's [$pattern, $negate,
// $stripLeadingSlash] arrays.
type ExcludePattern struct {
	Pattern           string
	Negate            bool
	StripLeadingSlash bool
}

// excludeFilter is what ArchivableFilesFinder calls on each filter.
type excludeFilter interface {
	Filter(relativePath string, exclude bool) (bool, error)
}

// BaseExcludeFilter ports BaseExcludeFilter.
type BaseExcludeFilter struct {
	sourcePath      string
	excludePatterns []ExcludePattern
}

// Filter ports BaseExcludeFilter::filter: whether the file at relativePath
// (relative to the source path, with a leading slash) is excluded, given
// that a previous filter decided exclude. Negated patterns overwrite the
// decisions of previous filters.
//
// A PcreException is suppressed, as in PHP; a pattern that does not
// compile makes preg_match() emit a warning first, which Composer's
// ErrorHandler turns into the returned *util.ErrorException.
func (f *BaseExcludeFilter) Filter(relativePath string, exclude bool) (bool, error) {
	for _, p := range f.excludePatterns {
		path := relativePath
		if p.StripLeadingSlash {
			path = php.Substr(relativePath, 1)
		}

		ok, err := php.PregIsMatch(p.Pattern, path)
		if pcreErr, isPcre := errors.AsType[*php.PcreError](err); isPcre && pcreErr.Warning != "" {
			return exclude, &util.ErrorException{Message: pcreErr.Warning}
		}

		if err == nil && ok {
			exclude = !p.Negate
		}
	}

	return exclude, nil
}

// parseLines is BaseExcludeFilter::parseLines: the patterns lineParser
// makes of the lines that are neither blank nor comments.
func parseLines(lines []string, lineParser func(line string) (ExcludePattern, bool)) []ExcludePattern {
	var patterns []ExcludePattern

	for _, line := range lines {
		line = php.Trim(line)

		if !php.ToBool(line) || strings.HasPrefix(line, "#") {
			continue
		}

		if p, ok := lineParser(line); ok {
			patterns = append(patterns, p)
		}
	}

	return patterns
}

// generatePatterns is BaseExcludeFilter::generatePatterns.
func generatePatterns(rules []string) []ExcludePattern {
	patterns := make([]ExcludePattern, 0, len(rules))
	for _, rule := range rules {
		patterns = append(patterns, generatePattern(rule))
	}

	return patterns
}

// generatePattern is BaseExcludeFilter::generatePattern: the exclude
// pattern of a gitignore rule.
func generatePattern(rule string) ExcludePattern {
	negate := false
	pattern := ""

	if rule != "" && rule[0] == '!' {
		negate = true
		rule = strings.TrimLeft(rule, "!")
	}

	if firstSlashPosition := strings.IndexByte(rule, '/'); firstSlashPosition == 0 {
		pattern = "^/"
	} else if firstSlashPosition < 0 || len(rule)-1 == firstSlashPosition {
		pattern = "/"
	}

	rule = strings.Trim(rule, "/")

	// remove delimiters as well as caret (^) and dollar sign ($) from the
	// regex
	regex := globToRegex(rule)
	rule = regex[2 : len(regex)-2]

	return ExcludePattern{Pattern: "{" + pattern + rule + "(?=$|/)}", Negate: negate}
}

// ComposerExcludeFilter ports ComposerExcludeFilter: the exclude rules of
// composer.json's archive.exclude.
type ComposerExcludeFilter struct{ BaseExcludeFilter }

// NewComposerExcludeFilter ports ComposerExcludeFilter::__construct.
func NewComposerExcludeFilter(sourcePath string, excludeRules []string) *ComposerExcludeFilter {
	return &ComposerExcludeFilter{BaseExcludeFilter{sourcePath: sourcePath, excludePatterns: generatePatterns(excludeRules)}}
}

// GitExcludeFilter ports GitExcludeFilter: the export-ignore attributes of
// the source path's .gitattributes.
type GitExcludeFilter struct {
	BaseExcludeFilter
	excludedDirs map[string]bool
	macros       map[string][]gitAttribute
}

// gitAttribute is one attribute of a .gitattributes line: its name and
// whether the line sets it (rather than unsetting, resetting or giving it a
// value).
type gitAttribute struct {
	name string
	set  bool
}

const gitAttributeName = `(?!builtin_)[A-Za-z0-9_.][A-Za-z0-9_.-]*`

var (
	gitQuotedPattern  = php.MustCompile(`~^"((?:[^"\\]|\\(?:[abfnrtv"\\]|[0-3][0-7]{2}))*)"(.*)$~D`)
	gitAttributeMatch = php.MustCompile(`{^([!-]?)(` + gitAttributeName + `)(=.*)?$}D`)
	gitMacroName      = php.MustCompile(`{^\[attr\](` + gitAttributeName + `)$}D`)
)

// NewGitExcludeFilter ports GitExcludeFilter::__construct. Reading the
// file fails with the *util.ErrorException Composer's ErrorHandler makes
// of file()'s warning. Macros apply to every line, wherever they are
// defined.
func NewGitExcludeFilter(sourcePath string) (*GitExcludeFilter, error) {
	f := &GitExcludeFilter{
		BaseExcludeFilter: BaseExcludeFilter{sourcePath: sourcePath},
		excludedDirs:      map[string]bool{},
		macros:            map[string][]gitAttribute{},
	}

	path := sourcePath + "/.gitattributes"
	if _, err := os.Stat(path); err != nil {
		return f, nil
	}

	lines, err := phpFile(path)
	if err != nil {
		return nil, err
	}

	for _, line := range lines {
		pattern, attributes, ok, err := parseGitAttributes(php.Trim(line))
		if err != nil {
			return nil, err
		}

		if !ok {
			continue
		}

		m, err := gitMacroName.Match(pattern)
		if err != nil {
			return nil, err
		}

		if m != nil {
			f.macros[m.Get(1)] = attributes
		}
	}

	f.excludePatterns = append(f.excludePatterns, parseLines(lines, f.ParseGitAttributesLine)...)

	return f, nil
}

// Filter ports GitExcludeFilter::filter: git archive skips export-ignored
// directories without looking inside, so a later rule cannot re-include
// anything below them.
func (f *GitExcludeFilter) Filter(relativePath string, exclude bool) (bool, error) {
	if pos := strings.LastIndexByte(relativePath, '/'); pos > 0 {
		excluded, err := f.isExcludedDir(relativePath[:pos])
		if err != nil || excluded {
			return excluded, err
		}
	}

	return f.BaseExcludeFilter.Filter(relativePath, exclude)
}

// isExcludedDir ports GitExcludeFilter::isExcludedDir.
func (f *GitExcludeFilter) isExcludedDir(dir string) (bool, error) {
	if excluded, ok := f.excludedDirs[dir]; ok {
		return excluded, nil
	}

	excluded := false

	if pos := strings.LastIndexByte(dir, '/'); pos > 0 {
		var err error
		if excluded, err = f.isExcludedDir(dir[:pos]); err != nil {
			return false, err
		}
	}

	if !excluded {
		var err error
		if excluded, err = f.BaseExcludeFilter.Filter(dir, false); err != nil {
			return false, err
		}
	}

	f.excludedDirs[dir] = excluded

	return excluded, nil
}

// ParseGitAttributesLine ports GitExcludeFilter::parseGitAttributesLine:
// the exclude pattern of a line that sets, unsets, resets or gives a value
// to export-ignore, directly or through a macro, or false (PHP's null).
func (f *GitExcludeFilter) ParseGitAttributesLine(line string) (ExcludePattern, bool) {
	pattern, attributes, ok, err := parseGitAttributes(line)
	if err != nil || !ok {
		return ExcludePattern{}, false
	}

	if pattern[0] == '!' || (len(pattern) > len("[attr]") && strings.HasPrefix(pattern, "[attr]")) {
		return ExcludePattern{}, false
	}

	exportIgnore, ok := f.resolveExportIgnore(attributes, map[string]bool{})
	if !ok {
		return ExcludePattern{}, false
	}

	if !exportIgnore {
		pattern = "!" + pattern
	}

	return generatePattern(pattern), true
}

// parseGitAttributes ports GitExcludeFilter::parseLine: the pattern of a
// line, unquoted with Git's escapes, and its attributes; ok is false (PHP's
// null) for a line without a pattern or with an invalid attribute.
func parseGitAttributes(line string) (pattern string, attributes []gitAttribute, ok bool, err error) {
	var attributeList string

	m, err := gitQuotedPattern.Match(line)
	if err != nil {
		return "", nil, false, err
	}

	if m != nil {
		pattern = php.Stripcslashes(m.Get(1))
		attributeList = m.Get(2)
	} else {
		parts, err := php.PregSplit(`#\s+#`, line, 2, 0)
		if err != nil {
			return "", nil, false, err
		}

		pattern = parts[0]
		if len(parts) > 1 {
			attributeList = parts[1]
		}
	}

	if pattern == "" {
		return "", nil, false, nil
	}

	words, err := php.PregSplit(`#\s+#`, attributeList, -1, php.PregSplitNoEmpty)
	if err != nil {
		return "", nil, false, err
	}

	for _, word := range words {
		am, err := gitAttributeMatch.Match(word)
		if err != nil {
			return "", nil, false, err
		}

		if am == nil {
			return "", nil, false, nil
		}

		_, hasValue := am.Group(3)
		attributes = append(attributes, gitAttribute{name: am.Get(2), set: am.Get(1) == "" && !hasValue})
	}

	return pattern, attributes, true, nil
}

// resolveExportIgnore ports GitExcludeFilter::resolveExportIgnore: the
// attributes applied in order, set macros expanded in place; ok is false
// (PHP's null) when none of them decides export-ignore.
func (f *GitExcludeFilter) resolveExportIgnore(attributes []gitAttribute, expanding map[string]bool) (exportIgnore, ok bool) {
	for _, a := range attributes {
		if a.name == "export-ignore" {
			exportIgnore, ok = a.set, true

			continue
		}

		macro, isMacro := f.macros[a.name]
		if !a.set || !isMacro || expanding[a.name] {
			continue
		}

		nested := maps.Clone(expanding)
		nested[a.name] = true

		if macroIgnore, macroOK := f.resolveExportIgnore(macro, nested); macroOK {
			exportIgnore, ok = macroIgnore, true
		}
	}

	return exportIgnore, ok
}

// phpFile is file($path): the lines of a file, each with its "\n". Its
// failures are the warnings PHP emits, as ErrorExceptions (only
// GitExcludeFilter calls it).
func phpFile(path string) ([]string, error) {
	data, err := os.ReadFile(path)

	switch {
	case errors.Is(err, syscall.EISDIR):
		// PHP opens directories, then fails to read them
		return nil, &util.ErrorException{Message: "file(): Read of 8192 bytes failed with errno=21 Is a directory"}
	case err != nil:
		return nil, &util.ErrorException{Message: "file(" + path + "): Failed to open stream: " + php.Strerror(err)}
	}

	var lines []string
	for line := range bytes.Lines(data) {
		lines = append(lines, string(line))
	}

	return lines, nil
}
