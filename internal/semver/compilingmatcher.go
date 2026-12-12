// Ports src/CompilingMatcher.php.

package semver

import (
	"strings"
	"sync"
)

// compiledMatcher is what ConstraintInterface::compile() returns, as an
// evaluable function instead of PHP source. kind distinguishes the literal
// 'true' and 'false' results, which MultiConstraint::compile() folds.
type compiledMatcher struct {
	kind matcherKind
	fn   func(v string, b bool) bool
}

type matcherKind uint8

const (
	matcherKindExpr matcherKind = iota
	matcherKindTrue
	matcherKindFalse
)

var (
	matcherTrue  = compiledMatcher{kind: matcherKindTrue}
	matcherFalse = compiledMatcher{kind: matcherKindFalse}
)

func matcherExpr(fn func(v string, b bool) bool) compiledMatcher {
	return compiledMatcher{kind: matcherKindExpr, fn: fn}
}

// eval runs the compiled code with $v = v and $b = b.
func (m compiledMatcher) eval(v string, b bool) bool {
	switch m.kind {
	case matcherKindTrue:
		return true
	case matcherKindFalse:
		return false
	default:
		return m.fn(v, b)
	}
}

// compilingMatcher is the namespace for CompilingMatcher's static methods.
type compilingMatcher struct{}

// CompilingMatcher ports Composer\Semver\CompilingMatcher: it compiles a
// constraint for an operator once and caches every result. Its results are
// those of the compiled code, which differ from Matches() in a few corner
// cases, exactly as in PHP.
var CompilingMatcher compilingMatcher

// compilingMatcherCache ports $compiledCheckerCache and $resultCache,
// keyed by operator, then constraint string, then (for results) version.
var compilingMatcherCache = struct {
	sync.RWMutex
	compiled map[Op]map[string]compiledMatcher
	results  map[Op]map[string]map[string]bool
}{
	compiled: map[Op]map[string]compiledMatcher{},
	results:  map[Op]map[string]map[string]bool{},
}

// Clear ports CompilingMatcher::clear().
func (compilingMatcher) Clear() {
	c := &compilingMatcherCache
	c.Lock()
	c.compiled = map[Op]map[string]compiledMatcher{}
	c.results = map[Op]map[string]map[string]bool{}
	c.Unlock()
}

// Match ports CompilingMatcher::match($constraint, $operator, $version):
// whether version, with the given operator, matches constraint. operator
// must be one of the Op constants.
//
// Cache hits do not allocate.
func (compilingMatcher) Match(constraint ConstraintInterface, operator Op, version string) bool {
	var buf [128]byte
	constraintString := appendConstraintString(buf[:0], constraint)

	c := &compilingMatcherCache
	c.RLock()
	result, ok := c.results[operator][string(constraintString)][version]
	c.RUnlock()
	if ok {
		return result
	}

	result = checker(constraint, operator, constraintString).eval(version, strings.HasPrefix(version, "dev-"))
	c.Lock()
	byConstraint := c.results[operator]
	if byConstraint == nil {
		byConstraint = map[string]map[string]bool{}
		c.results[operator] = byConstraint
	}
	byVersion := byConstraint[string(constraintString)]
	if byVersion == nil {
		byVersion = map[string]bool{}
		byConstraint[string(constraintString)] = byVersion
	}
	byVersion[version] = result
	c.Unlock()

	return result
}

// Matcher returns Match(constraint, operator, version) as a function of
// version, for matching one constraint against many versions: it finds
// (or compiles) the constraint's checker once, and leaves the result
// cache alone, whose entries are what the checker gives. It is safe to
// call the function from several goroutines at once.
func (compilingMatcher) Matcher(constraint ConstraintInterface, operator Op) func(version string) bool {
	var buf [128]byte
	compiled := checker(constraint, operator, appendConstraintString(buf[:0], constraint))

	return func(version string) bool {
		return compiled.eval(version, strings.HasPrefix(version, "dev-"))
	}
}

// checker returns the cached compiled checker of constraint, whose string
// form is constraintString, for operator, compiling it on a miss.
func checker(constraint ConstraintInterface, operator Op, constraintString []byte) compiledMatcher {
	c := &compilingMatcherCache
	c.RLock()
	compiled, ok := c.compiled[operator][string(constraintString)]
	c.RUnlock()
	if ok {
		return compiled
	}

	compiled = constraint.compile(operator)
	c.Lock()
	byConstraint := c.compiled[operator]
	if byConstraint == nil {
		byConstraint = map[string]compiledMatcher{}
		c.compiled[operator] = byConstraint
	}
	byConstraint[string(constraintString)] = compiled
	c.Unlock()

	return compiled
}

// appendConstraintString appends (string) $constraint. It dispatches
// statically so that dst can stay on the caller's stack.
func appendConstraintString(dst []byte, constraint ConstraintInterface) []byte {
	switch c := constraint.(type) {
	case *Constraint:
		return c.appendString(dst)
	case *MultiConstraint:
		return c.appendString(dst)
	default:
		return append(dst, c.String()...)
	}
}
