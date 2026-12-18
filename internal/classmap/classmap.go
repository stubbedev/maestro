// Ports src/ClassMap.php.

package classmap

import (
	"iter"
	"slices"
	"strings"
)

// ClassMap is the result of a scan: class names mapped to the file they
// were found in, in insertion order (a PHP array), plus the ambiguous
// classes and PSR violations seen along the way. The zero value is empty.
type ClassMap struct {
	classes []string // keys of $map in order
	paths   []string // values of $map, parallel to classes
	index   map[string]int

	ambiguous      []AmbiguousClass
	ambiguousIndex map[string]int

	// psrViolations is $psrViolations: an ordered map from path to the
	// violations found in it. Entries removed by unset() are marked dead
	// (nil list) so that a later insert of the same path goes to the end,
	// as in PHP.
	psrViolations []psrViolationsOfPath
	psrIndex      map[string]int
	psrLive       int
}

// AmbiguousClass is a class found in more than one file: Paths are the
// files other than the one it is mapped to, in the order they were found.
type AmbiguousClass struct {
	Class string
	Paths []string
}

// PsrViolation is one entry of getRawPsrViolations().
type PsrViolation struct {
	Warning   string
	ClassName string
}

type psrViolationsOfPath struct {
	path       string
	violations []PsrViolation // nil once removed
}

// Map returns the class map, which is a list of paths indexed by class name
// (getMap()), in order.
func (m *ClassMap) Map() iter.Seq2[string, string] {
	return func(yield func(string, string) bool) {
		for i, class := range m.classes {
			if !yield(class, m.paths[i]) {
				return
			}
		}
	}
}

// Classes returns the mapped class names in order (array_keys(getMap())).
// The slice is owned by the ClassMap.
func (m *ClassMap) Classes() []string { return m.classes }

// PsrViolations returns the warning strings of the PSR-0/4 violations that
// were detected (getPsrViolations()).
//
// Violations are for ex a class which is in the wrong file/directory and
// thus should not be found using psr-0/psr-4 autoloading but was found by
// the ClassMapGenerator as it scans all files. This only happens when
// scanning paths using the psr-0/psr-4 autoload type.
func (m *ClassMap) PsrViolations() []string {
	var warnings []string
	for _, p := range m.psrViolations {
		for _, v := range p.violations {
			warnings = append(warnings, v.Warning)
		}
	}

	return warnings
}

// RawPsrViolations returns the violations by file path
// (getRawPsrViolations()), in order.
func (m *ClassMap) RawPsrViolations() iter.Seq2[string, []PsrViolation] {
	return func(yield func(string, []PsrViolation) bool) {
		for _, p := range m.psrViolations {
			if p.violations != nil && !yield(p.path, p.violations) {
				return
			}
		}
	}
}

// AmbiguousClasses returns the classes that were found in several files
// (getAmbiguousClasses()). To get the path a class is mapped to, call
// ClassPath.
//
// Paths matching duplicatesFilter are left out, and classes left without
// paths are dropped; a nil filter returns everything (PHP's false). PHP's
// default filter, which ignores paths containing test(s), fixture(s),
// example(s) or stub(s) as those are typically dummy classes, is
// DefaultDuplicatesFilter.
func (m *ClassMap) AmbiguousClasses(duplicatesFilter Matcher) ([]AmbiguousClass, error) {
	if duplicatesFilter == nil {
		return m.ambiguous, nil
	}
	var result []AmbiguousClass
	for _, a := range m.ambiguous {
		var paths []string
		for _, path := range a.Paths {
			matched, err := duplicatesFilter.IsMatch(strings.ReplaceAll(path, `\`, "/"))
			if err != nil {
				return nil, err
			}
			if !matched {
				paths = append(paths, path)
			}
		}
		if len(paths) > 0 {
			result = append(result, AmbiguousClass{Class: a.Class, Paths: paths})
		}
	}

	return result, nil
}

// AmbiguousFolders returns the sets of paths which are identical except
// for their casing (getAmbiguousFolders()). Case-insensitive filesystems
// fold each such set into a single file or directory, so a project which
// autoloads correctly on a case-sensitive filesystem can behave
// differently there.
//
// Every folder or file whose own name differs in casing is reported, while
// differences a path only inherits from a parent folder are reported once
// at that parent's level. A nil filter returns everything (PHP's false);
// DefaultDuplicatesFilter ignores the paths of tests, fixtures, examples and
// stubs, as those are typically dummy classes, but only leaves a set out
// when every path below it is ignored.
func (m *ClassMap) AmbiguousFolders(duplicatesFilter Matcher) ([][]string, error) {
	paths := make([]string, 0, len(m.classes)+len(m.ambiguous))
	for _, path := range m.paths {
		paths = append(paths, strings.ReplaceAll(path, `\`, "/"))
	}
	// a class found in several files only has one of them in the map, but the
	// others are just as relevant here, and typically are the renamed
	// folder's stale copies
	for _, a := range m.ambiguous {
		for _, path := range a.Paths {
			paths = append(paths, strings.ReplaceAll(path, `\`, "/"))
		}
	}

	t := newFolderTrie(len(paths) + len(paths)/4)
	leaves := make([]int, len(paths))
	var ids []int
	var ends []int
	previous := ""
	for i, path := range paths {
		if i > 0 && path == previous {
			leaves[i] = leaves[i-1]

			continue
		}
		common := commonPrefix(path, previous)
		k := 0
		for k < len(ends) && ends[k] < common {
			k++
		}
		ids, ends = ids[:k], ends[:k]
		parent, offset := -1, 0
		if k > 0 {
			parent, offset = ids[k-1], ends[k-1]+1
		}
		previous = path
		rootLength := pathRootLength(path)
		for {
			end := len(path)
			if j := strings.IndexByte(path[offset:], '/'); j >= 0 {
				end = offset + j
			}
			name := path[offset:end]
			parent = t.child(parent, name)
			if name != "" && end > rootLength {
				t.register(parent, path[:end], offset)
			}
			ids, ends = append(ids, parent), append(ends, end)
			if end == len(path) {
				break
			}
			offset = end + 1
		}
		leaves[i] = parent
	}

	if len(t.variants) == 0 {
		return nil, nil
	}

	var relevant []bool
	if duplicatesFilter != nil {
		relevant = make([]bool, len(t.nodes))
		var failed string
		var failure error
		for i, path := range paths {
			if i > 0 && path == paths[i-1] {
				continue
			}
			matched, err := duplicatesFilter.IsMatch(path)
			if err != nil {
				if failure == nil || path < failed {
					failed, failure = path, err
				}

				continue
			}
			if matched {
				continue
			}
			for id := leaves[i]; id >= 0 && !relevant[id]; id = t.nodes[id].parent {
				relevant[id] = true
			}
		}
		if failure != nil {
			return nil, failure
		}
	}

	type folder struct {
		folded string
		paths  []string
	}
	folders := make([]folder, 0, len(t.variants))
	for id, variants := range t.variants {
		if relevant != nil && !relevant[id] {
			continue
		}
		set := append([]string{t.nodes[id].prefix}, variants...)
		slices.Sort(set)
		folders = append(folders, folder{foldCase(set[0]), set})
	}
	slices.SortFunc(folders, func(a, b folder) int { return strings.Compare(a.folded, b.folded) })

	var ambiguous [][]string
	for _, f := range folders {
		ambiguous = append(ambiguous, f.paths)
	}

	return ambiguous, nil
}

// folderTrie is the tree of the paths AmbiguousFolders walks, each node
// being a path prefix ending with a whole segment, folded: paths which only
// differ in casing share their nodes.
type folderTrie struct {
	nodes []folderNode
	// slots is an open addressing hash table of the nodes by parent and
	// folded name, of 1<<bits slots: 0 for an empty slot, a node's index
	// plus one otherwise
	slots []int
	bits  int
	// variants holds, for the nodes whose prefixes are written with several
	// last segment names, the lowest prefix written with each name other
	// than the one of the node's prefix
	variants map[int][]string
}

// folderNode is a node of a folderTrie.
type folderNode struct {
	parent int
	hash   uint
	// name is the node's last segment as first written
	name string
	// prefix is the lowest prefix registered for the node with the name of
	// the first one registered, "" for none
	prefix string
}

// newFolderTrie returns a folderTrie with room for about size nodes.
func newFolderTrie(size int) folderTrie {
	bits := 4
	for 1<<bits < 2*size {
		bits++
	}

	return folderTrie{nodes: make([]folderNode, 0, size), slots: make([]int, 1<<bits), bits: bits}
}

// child returns the node for the segment name below parent, -1 for none,
// adding it if needed.
func (t *folderTrie) child(parent int, name string) int {
	h := uint(0x811c9dc5)
	if parent >= 0 {
		h = t.nodes[parent].hash
	}
	rest := name
	for len(rest) >= 4 {
		h = (h ^ (uint(rest[0]|0x20) | uint(rest[1]|0x20)<<8 | uint(rest[2]|0x20)<<16 | uint(rest[3]|0x20)<<24)) * 0x9e3779b1
		h ^= h >> 15
		rest = rest[4:]
	}
	for i := range len(rest) {
		h = (h ^ uint(rest[i]|0x20)) * 0x9e3779b1
	}
	h ^= h >> 16
	h *= 0x85ebca6b
	h ^= h >> 13
	h *= 0xc2b2ae35
	h ^= h >> 16
	mask := uint(1)<<t.bits - 1
	i := h & mask
	for ; t.slots[i] != 0; i = (i + 1) & mask {
		if n := &t.nodes[t.slots[i]-1]; n.hash == h && n.parent == parent && asciiEqualFold(n.name, name) {
			return t.slots[i] - 1
		}
	}
	t.nodes = append(t.nodes, folderNode{parent: parent, hash: h, name: name})
	t.slots[i] = len(t.nodes)
	if 2*len(t.nodes) > len(t.slots) {
		t.grow()
	}

	return len(t.nodes) - 1
}

// grow doubles the size of t.slots.
func (t *folderTrie) grow() {
	t.bits++
	slots := make([]int, 1<<t.bits)
	mask := uint(1)<<t.bits - 1
	for _, s := range t.slots {
		if s == 0 {
			continue
		}
		i := t.nodes[s-1].hash & mask
		for slots[i] != 0 {
			i = (i + 1) & mask
		}
		slots[i] = s
	}
	t.slots = slots
}

// asciiEqualFold reports whether a and b are equal once folded as foldCase
// does.
func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		if c, d := a[i], b[i]; c != d && (c|0x20 != d|0x20 || !isASCIILetter(c)) {
			return false
		}
	}

	return true
}

// register records that node id is written as prefix, whose last segment
// starts at offset. Only the lowest prefix of each last segment name is
// kept, as paths which only differ by the casing of a parent are reported
// at that parent's level.
func (t *folderTrie) register(id int, prefix string, offset int) {
	n := &t.nodes[id]
	if n.prefix == "" {
		n.prefix = prefix

		return
	}
	name := prefix[offset:]
	if n.prefix[offset:] == name {
		n.prefix = min(n.prefix, prefix)

		return
	}
	variants := t.variants[id]
	for i, variant := range variants {
		if variant[offset:] == name {
			variants[i] = min(variant, prefix)

			return
		}
	}
	if t.variants == nil {
		t.variants = make(map[int][]string)
	}
	t.variants[id] = append(variants, prefix)
}

// pathRootLength is the length of the drive letter or stream wrapper scheme
// at the start of path, 0 for none: the match of findAmbiguousFolders()'
// pattern '{^(?:[0-9a-z]{2,}+:(?://(?:[a-z]:)?)?|[a-z]:)}i'.
func pathRootLength(path string) int {
	n := 0
	for n < len(path) && isASCIIAlnum(path[n]) {
		n++
	}
	switch {
	case n >= 2:
		if n == len(path) || path[n] != ':' {
			return 0
		}
		n++
		if strings.HasPrefix(path[n:], "//") {
			n += 2
			if n+1 < len(path) && isASCIILetter(path[n]) && path[n+1] == ':' {
				n += 2
			}
		}

		return n
	case n == 1 && isASCIILetter(path[0]) && len(path) > 1 && path[1] == ':':
		return 2
	default:
		return 0
	}
}

func isASCIILetter(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }

func isASCIIAlnum(c byte) bool { return c >= '0' && c <= '9' || isASCIILetter(c) }

// foldCase is foldCase(): it lowercases ASCII characters only, as strtolower
// is locale dependent before PHP 8.2.
func foldCase(s string) string {
	b := []byte(s)
	for i := range b {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}

	return string(b)
}

// Sort sorts the class map alphabetically by class names (ksort()). Class
// names are never numeric strings, so PHP compares them bytewise. The index
// of class names is rebuilt by the next lookup.
func (m *ClassMap) Sort() {
	type entry struct{ class, path string }
	entries := make([]entry, len(m.classes))
	for i, class := range m.classes {
		entries[i] = entry{class, m.paths[i]}
	}
	slices.SortFunc(entries, func(a, b entry) int { return strings.Compare(a.class, b.class) })
	classes := make([]string, len(entries))
	paths := make([]string, len(entries))
	for i, e := range entries {
		classes[i], paths[i] = e.class, e.path
	}
	m.classes, m.paths, m.index = classes, paths, nil
}

// classIndex returns the position of className in the map, rebuilding the
// index after Sort.
func (m *ClassMap) classIndex(className string) (int, bool) {
	if m.index == nil && len(m.classes) > 0 {
		m.index = make(map[string]int, len(m.classes))
		for i, class := range m.classes {
			m.index[class] = i
		}
	}
	i, ok := m.index[className]

	return i, ok
}

// AddClass maps className to path (addClass()), replacing any previous
// path, and drops the PSR violations recorded for that path.
func (m *ClassMap) AddClass(className, path string) {
	m.unsetPsrViolations(strings.ReplaceAll(path, `\`, "/"))
	if i, ok := m.classIndex(className); ok {
		m.paths[i] = path

		return
	}
	if m.index == nil {
		m.index = make(map[string]int)
	}
	m.index[className] = len(m.classes)
	m.classes = append(m.classes, className)
	m.paths = append(m.paths, path)
}

// ClassPath returns the path className is mapped to (getClassPath()).
func (m *ClassMap) ClassPath(className string) (string, error) {
	if i, ok := m.classIndex(className); ok {
		return m.paths[i], nil
	}

	return "", newException(classOutOfBounds, "Class "+className+" is not present in the map")
}

// HasClass reports whether className is mapped.
func (m *ClassMap) HasClass(className string) bool {
	_, ok := m.classIndex(className)

	return ok
}

// path returns the path of a class known to be mapped.
func (m *ClassMap) path(className string) string {
	i, _ := m.classIndex(className)

	return m.paths[i]
}

// AddPsrViolation records a violation found in path.
func (m *ClassMap) AddPsrViolation(warning, className, path string) {
	path = strings.TrimRight(strings.ReplaceAll(path, `\`, "/"), "/")
	v := PsrViolation{Warning: warning, ClassName: className}
	if i, ok := m.psrIndex[path]; ok {
		m.psrViolations[i].violations = append(m.psrViolations[i].violations, v)

		return
	}
	if m.psrIndex == nil {
		m.psrIndex = make(map[string]int)
	}
	m.psrIndex[path] = len(m.psrViolations)
	m.psrViolations = append(m.psrViolations, psrViolationsOfPath{path: path, violations: []PsrViolation{v}})
	m.psrLive++
}

// ClearPsrViolationsByPath drops the violations of pathPrefix and of
// every path below it.
func (m *ClassMap) ClearPsrViolationsByPath(pathPrefix string) {
	pathPrefix = strings.TrimRight(strings.ReplaceAll(pathPrefix, `\`, "/"), "/")
	for _, p := range m.psrViolations {
		if p.violations != nil && (p.path == pathPrefix || strings.HasPrefix(p.path, pathPrefix+"/")) {
			m.unsetPsrViolations(p.path)
		}
	}
}

// unsetPsrViolations is unset($this->psrViolations[$path]).
func (m *ClassMap) unsetPsrViolations(path string) {
	i, ok := m.psrIndex[path]
	if !ok {
		return
	}
	delete(m.psrIndex, path)
	m.psrViolations[i].violations = nil
	m.psrLive--
	if m.psrLive == 0 {
		m.psrViolations = m.psrViolations[:0]
	}
}

// AddAmbiguousClass records another path className was found in.
func (m *ClassMap) AddAmbiguousClass(className, path string) {
	if i, ok := m.ambiguousIndex[className]; ok {
		m.ambiguous[i].Paths = append(m.ambiguous[i].Paths, path)

		return
	}
	if m.ambiguousIndex == nil {
		m.ambiguousIndex = make(map[string]int)
	}
	m.ambiguousIndex[className] = len(m.ambiguous)
	m.ambiguous = append(m.ambiguous, AmbiguousClass{Class: className, Paths: []string{path}})
}

// Count returns the number of mapped classes.
func (m *ClassMap) Count() int { return len(m.classes) }

// Matcher is a compiled PHP regex as the generator uses it:
// Preg::isMatch(), whether it matches anywhere in s, failing with the
// PcreException Preg throws. *php.Regexp is one. Matchers handed to a
// Generator are called from several goroutines at once.
type Matcher interface {
	IsMatch(s string) (bool, error)
}

// DefaultDuplicatesFilter is getAmbiguousClasses()' default filter,
// '{(?:^|/)(test|fixture|example|stub)s?/}i': a path segment that is test,
// fixture, example or stub, optionally plural, in any ASCII case, at the
// start of the path or after a slash.
var DefaultDuplicatesFilter Matcher = duplicatesFilter{}

type duplicatesFilter struct{}

func (duplicatesFilter) IsMatch(s string) (bool, error) { return matchesDuplicates(s), nil }

func matchesDuplicates(s string) bool {
	for i := -1; i < len(s); i++ {
		if i >= 0 && s[i] != '/' {
			continue
		}
		rest := s[i+1:]
		for _, word := range [...]string{"test", "fixture", "example", "stub"} {
			if len(rest) <= len(word) || !equalFold(rest[:len(word)], word) {
				continue
			}
			end := len(word)
			if rest[end] == 's' || rest[end] == 'S' {
				// s? is greedy but gives the s back if no slash follows.
				if end+1 < len(rest) && rest[end+1] == '/' {
					return true
				}
			}
			if rest[end] == '/' {
				return true
			}
		}
	}

	return false
}
