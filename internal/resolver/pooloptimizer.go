// Ports src/Composer/DependencyResolver/PoolOptimizer.php.

package resolver

import (
	"encoding/binary"
	"slices"
	"strings"

	"github.com/stubbedev/maestro/internal/php"
	"github.com/stubbedev/maestro/internal/pkg"
	"github.com/stubbedev/maestro/internal/repository"
	"github.com/stubbedev/maestro/internal/semver"
	"github.com/stubbedev/maestro/internal/util"
)

// constraintSet is array<string, ConstraintInterface>: constraints by
// their string form, in insertion order.
type constraintSet = repository.NameMap[semver.ConstraintInterface]

// PoolOptimizer ports Composer\DependencyResolver\PoolOptimizer: it
// removes packages from the pool that cannot change the solution.
type PoolOptimizer struct {
	policy Policy

	irremovablePackages           idSet
	requireConstraintsPerPackage  map[string]*constraintSet
	conflictConstraintsPerPackage map[string]*constraintSet
	packagesToRemove              idSet
	aliasesPerPackage             map[int][]pkg.PackageInterface
	removedVersionsByPackage      map[pkg.PackageInterface]*VersionMap

	// expanded memoizes expandDisjunctiveMultiConstraints per constraint
	// object (the loaders share the objects of equal constraint strings).
	expanded map[semver.ConstraintInterface][]semver.ConstraintInterface
}

// NewPoolOptimizer is new PoolOptimizer($policy).
func NewPoolOptimizer(policy Policy) *PoolOptimizer {
	return &PoolOptimizer{policy: policy}
}

// Optimize ports optimize: a new pool without the packages that can be
// optimized away.
func (o *PoolOptimizer) Optimize(request *Request, pool *Pool) (*Pool, error) {
	o.irremovablePackages = newIDSet(pool)
	o.requireConstraintsPerPackage = map[string]*constraintSet{}
	o.conflictConstraintsPerPackage = map[string]*constraintSet{}
	o.packagesToRemove = newIDSet(pool)
	o.aliasesPerPackage = map[int][]pkg.PackageInterface{}
	o.removedVersionsByPackage = map[pkg.PackageInterface]*VersionMap{}
	o.expanded = map[semver.ConstraintInterface][]semver.ConstraintInterface{}

	if err := o.prepare(request, pool); err != nil {
		return nil, err
	}

	if err := o.optimizeByIdenticalDependencies(pool); err != nil {
		return nil, err
	}

	if err := o.optimizeImpossiblePackagesAway(request, pool); err != nil {
		return nil, err
	}

	optimizedPool := o.applyRemovalsToPool(pool)

	// No need to run this recursively at the moment
	// because the current optimizations cannot provide
	// even more gains when ran again. Might change
	// in the future with additional optimizations.

	o.irremovablePackages = idSet{}
	o.requireConstraintsPerPackage = nil
	o.conflictConstraintsPerPackage = nil
	o.packagesToRemove = idSet{}
	o.aliasesPerPackage = nil
	o.removedVersionsByPackage = nil
	o.expanded = nil

	return optimizedPool, nil
}

func (o *PoolOptimizer) prepare(request *Request, pool *Pool) error {
	irremovableGroups := &repository.NameMap[[]semver.ConstraintInterface]{}

	// Mark fixed or locked packages as irremovable
	for _, p := range request.FixedOrLockedPackages() {
		group, _ := irremovableGroups.Get(p.Name())
		irremovableGroups.Set(p.Name(), append(group, semver.NewConstraintOp(semver.OpEQ, p.Version())))
	}

	// Extract requested package requirements
	for require, constraint := range request.Requires().All() {
		o.extractConstraints(o.requireConstraintsPerPackage, require, constraint)
	}

	// First pass over all packages to extract information and mark package constraints irremovable.
	// The loaders share the link objects of equal requirements between
	// versions; a link's constraints are extracted once (again, they would
	// only set the same strings to equal constraints).
	extractedRequires := map[*pkg.Link]struct{}{}
	extractedConflicts := map[*pkg.Link]struct{}{}
	for _, p := range pool.Packages() {
		// Extract package requirements
		for link := range p.Requires().Values() {
			if _, ok := extractedRequires[link]; !ok {
				extractedRequires[link] = struct{}{}
				o.extractConstraints(o.requireConstraintsPerPackage, link.Target(), link.Constraint())
			}
		}
		// Extract package conflicts
		for link := range p.Conflicts().Values() {
			if _, ok := extractedConflicts[link]; !ok {
				extractedConflicts[link] = struct{}{}
				o.extractConstraints(o.conflictConstraintsPerPackage, link.Target(), link.Constraint())
			}
		}

		// Keep track of alias packages for every package so if either the alias or aliased is kept
		// we keep the others as they are a unit of packages really
		if alias, ok := p.(pkg.Alias); ok {
			id := alias.AliasOf().ID()
			o.aliasesPerPackage[id] = append(o.aliasesPerPackage[id], p)
		}
	}

	irremovableConstraints := make(map[string]semver.ConstraintInterface, irremovableGroups.Len())
	for packageName, constraints := range irremovableGroups.All() {
		if len(constraints) == 1 {
			irremovableConstraints[packageName] = constraints[0]

			continue
		}
		multi, err := semver.NewMultiConstraint(constraints, false)
		if err != nil {
			return err
		}
		irremovableConstraints[packageName] = multi
	}

	// Mark the packages as irremovable based on the constraints
	for _, p := range pool.Packages() {
		constraint, ok := irremovableConstraints[p.Name()]
		if !ok {
			continue
		}

		if semver.CompilingMatcher.Match(constraint, semver.OpEQ, p.Version()) {
			o.markPackageIrremovable(p)
		}
	}

	return nil
}

func (o *PoolOptimizer) markPackageIrremovable(p pkg.PackageInterface) {
	o.irremovablePackages.add(p.ID())
	if alias, ok := p.(pkg.Alias); ok {
		// recursing here so aliasesPerPackage for the aliasOf can be checked
		// and all its aliases marked as irremovable as well
		o.markPackageIrremovable(alias.AliasOf())
	}

	for _, aliasPackage := range o.aliasesPerPackage[p.ID()] {
		o.irremovablePackages.add(aliasPackage.ID())
	}
}

func (o *PoolOptimizer) applyRemovalsToPool(pool *Pool) *Pool {
	packages := make([]pkg.PackageInterface, 0, pool.Count()-o.packagesToRemove.len())
	removedVersions := &repository.NameMap[*VersionMap]{}
	for _, p := range pool.Packages() {
		if !o.packagesToRemove.has(p.ID()) {
			packages = append(packages, p)
		} else {
			versions, ok := removedVersions.Get(p.Name())
			if !ok {
				versions = &VersionMap{}
				removedVersions.Set(p.Name(), versions)
			}
			versions.Set(p.Version(), p.PrettyVersion())
		}
	}

	return NewPool(packages, pool.UnacceptableFixedOrLockedPackages(), &Removed{
		Versions:  removedVersions,
		ByPackage: o.removedVersionsByPackage,
		Policy:    pool.AllPolicyRemovedVersions(),
	})
}

func (o *PoolOptimizer) optimizeByIdenticalDependencies(pool *Pool) error {
	// package name => group hash => dependency hash => package ids, each
	// level in insertion order; the hashes are ids of their strings
	// (hashIDs), the names indexes of the names packageHashes returns
	var nameOrder []int32
	perName := map[int32]*orderedIDs[orderedIDs[[]int32]]{}

	// The hashes of each package are computed in parallel (they only read
	// the pool), then filed in pool order, as the PHP loop files them.
	packages := pool.Packages()
	names, hashes := o.packageHashes(packages)
	for i, p := range packages {
		// If that package was already marked irremovable, we can skip
		// the entire process for it
		if o.irremovablePackages.has(p.ID()) {
			continue
		}

		if err := o.markPackageForRemoval(p.ID()); err != nil {
			return err
		}

		h := &hashes[i]
		for _, group := range h.groups {
			groups, ok := perName[group.name]
			if !ok {
				groups = &orderedIDs[orderedIDs[[]int32]]{}
				perName[group.name] = groups
				nameOrder = append(nameOrder, group.name)
			}
			byDependencies := groups.at(group.hash)
			ids := byDependencies.at(h.dependencyHash)
			*ids = append(*ids, literalOf(p.ID()))
		}
	}

	// The groups of different names often hold the same packages, in the
	// same order (a package and the names it replaces or provides); their
	// versions and preferred packages are the same, computed once.
	var groups []identicalGroup
	var selections []*groupSelection
	byPackages := map[string]*groupSelection{}
	var key []byte
	for _, name := range nameOrder {
		constraintGroups := perName[name]
		for i := range constraintGroups.vals {
			for _, packageIDs := range constraintGroups.vals[i].vals {
				key = key[:0]
				for _, id := range packageIDs {
					key = binary.LittleEndian.AppendUint32(key, uint32(id)) //nolint:gosec // a literal's bits
				}
				selection, ok := byPackages[string(key)]
				if !ok {
					selection = &groupSelection{packageIDs: packageIDs}
					byPackages[string(key)] = selection
					selections = append(selections, selection)
				}
				groups = append(groups, identicalGroup{packageName: names[name], selection: selection})
			}
		}
	}
	o.selectGroups(pool, selections)

	for _, group := range groups {
		selection := group.selection
		// Only one package in this constraint group has the same requirements, we're not allowed to remove that package
		if len(selection.packageIDs) == 1 {
			o.keepPackageInGroup(pool.PackageByID(int(selection.packageIDs[0])), group.packageName, selection.versions)

			continue
		}

		// Otherwise we find out which one is the preferred package in this constraint group which is
		// then not allowed to be removed either
		for _, preferredLiteral := range selection.preferred {
			o.keepPackageInGroup(pool.LiteralToPackage(preferredLiteral), group.packageName, selection.versions)
		}
	}

	return nil
}

// identicalGroup is a group of packages with identical dependencies, for
// one of their names, and what is selected of its packages.
type identicalGroup struct {
	packageName string
	selection   *groupSelection
}

// groupSelection is what is selected of the packages of the identical
// groups holding them in this order: the versions groupVersions gives for
// them and, of several packages, the ones the policy prefers. Groups
// share it; nothing modifies it once selectGroups set it.
type groupSelection struct {
	packageIDs []int32
	versions   *VersionMap
	preferred  []int32
}

// forkablePolicy is a Policy that can be used on several goroutines
// through forks of it (DefaultPolicy).
type forkablePolicy interface {
	Fork() Policy
}

// selectGroups sets the versions and preferred packages of the
// selections. They only read the pool, so they are computed in parallel
// when the policy can be forked (each fork computes what the policy
// would).
func (o *PoolOptimizer) selectGroups(pool *Pool, selections []*groupSelection) {
	compute := func(policy Policy, from, to int) {
		for _, selection := range selections[from:to] {
			selection.versions = groupVersions(pool, selection.packageIDs)
			if len(selection.packageIDs) > 1 {
				selection.preferred = policy.SelectPreferredPackages(pool, selection.packageIDs, "")
			}
		}
	}

	forkable, ok := o.policy.(forkablePolicy)
	if !ok {
		compute(o.policy, 0, len(selections))

		return
	}
	first := true
	parallelRanges(len(selections), func() func(from, to int) {
		// the first worker (the only one on a small pool) uses the policy
		policy := o.policy
		if !first {
			policy = forkable.Fork()
		}
		first = false

		return func(from, to int) { compute(policy, from, to) }
	})
}

// packageHashes are the hashes optimizeByIdenticalDependencies files a
// package under, as ids of their strings (hashIDs): its dependency hash,
// and the group hash of each of its names (and their require
// constraints) that has one.
type packageHashes struct {
	dependencyHash int32
	groups         []packageGroup
}

// packageGroup is a group hash of a package for one of its names (an
// index of the names packageHashes returns).
type packageGroup struct {
	name, hash int32
}

// namedMatcher is a constraint of a constraintSet, by its string, as a
// CompilingMatcher function of the version for the == operator.
type namedMatcher struct {
	str     string
	matches func(version string) bool
}

// packageHashes computes the hashes of each package of packages that is
// not irremovable, in parallel; they are the same in any order. It
// returns the names the groups refer to, and the hashes by package.
func (o *PoolOptimizer) packageHashes(packages []pkg.PackageInterface) ([]string, []packageHashes) {
	matchers := func(set *constraintSet) []namedMatcher {
		list := make([]namedMatcher, 0, set.Len())
		for str, constraint := range set.All() {
			list = append(list, namedMatcher{str: "require:" + str, matches: semver.CompilingMatcher.Matcher(constraint, semver.OpEQ)})
		}

		return list
	}
	names := make([]string, 0, len(o.requireConstraintsPerPackage))
	requires := make(map[string]int32, len(o.requireConstraintsPerPackage))
	requireMatchers := make([][]namedMatcher, 0, len(o.requireConstraintsPerPackage))
	for name, set := range o.requireConstraintsPerPackage {
		requires[name] = int32(len(names)) //nolint:gosec // as many as the pool's names
		names = append(names, name)
		requireMatchers = append(requireMatchers, matchers(set))
	}
	conflicts := make(map[string][]namedMatcher, len(o.conflictConstraintsPerPackage))
	for name, set := range o.conflictConstraintsPerPackage {
		list := make([]namedMatcher, 0, set.Len())
		for str, constraint := range set.All() {
			list = append(list, namedMatcher{str: "conflict:" + str, matches: semver.CompilingMatcher.Matcher(constraint, semver.OpEQ)})
		}
		conflicts[name] = list
	}

	ids := newHashIDs()
	out := make([]packageHashes, len(packages))
	newWorker := func() func(from, to int) {
		strs := map[semver.ConstraintInterface]string{}
		constraintString := func(c semver.ConstraintInterface) string {
			s, ok := strs[c]
			if !ok {
				s = c.String()
				strs[c] = s
			}

			return s
		}
		local := ids.local()

		var buf, replacesPart, conflictPart []byte
		hasher := dependencyHasher{constraintString: constraintString}
		// the groups of the worker's packages, each package's a slice of it
		var groups []packageGroup

		return func(from, to int) {
			for i := from; i < to; i++ {
				p := packages[i]
				if o.irremovablePackages.has(p.ID()) {
					continue
				}

				h := &out[i]
				buf = hasher.appendHash(buf[:0], p)
				h.dependencyHash = local.id(buf)
				version := p.Version()

				// The replaces and conflicts parts of the group hash only depend on
				// the package (and name), so they are computed once rather than for
				// every require constraint.
				replacesDone := false
				groupsStart := len(groups)

				for _, packageName := range p.Names(false) {
					name, ok := requires[packageName]
					if !ok {
						continue
					}

					if !replacesDone {
						replacesPart, replacesDone = appendReplacesHashPart(replacesPart[:0], p, constraintString), true
					}
					conflictPart = appendConflictHashPart(conflictPart[:0], conflicts[packageName], version)

					invariantHash := append(append([]byte(nil), replacesPart...), conflictPart...)
					addedToInvariantGroup := false
					for _, require := range requireMatchers[name] {
						if require.matches(version) {
							buf = buf[:0]
							buf = append(buf, require.str...)
							buf = append(buf, invariantHash...)
						} else {
							// Every non-matching constraint yields the same hash, only add
							// the package to it once
							if addedToInvariantGroup || len(invariantHash) == 0 {
								continue
							}
							addedToInvariantGroup = true
							buf = buf[:0]
							buf = append(buf, invariantHash...)
						}

						groups = append(groups, packageGroup{name: name, hash: local.id(buf)})
					}
				}
				h.groups = groups[groupsStart:len(groups):len(groups)]
			}
		}
	}
	parallelRanges(len(packages), newWorker)

	return names, out
}

// appendReplacesHashPart appends the part of a group hash for the
// replaces of p that match its version.
func appendReplacesHashPart(dst []byte, p pkg.PackageInterface, constraintString func(semver.ConstraintInterface) string) []byte {
	for link := range p.Replaces().Values() {
		if semver.CompilingMatcher.Matcher(link.Constraint(), semver.OpEQ)(p.Version()) {
			// Use the same hash part as the regular require hash because that's what the replacement does
			dst = append(dst, "require:"...)
			dst = append(dst, constraintString(link.Constraint())...)
		}
	}

	return dst
}

// appendConflictHashPart appends the part of a group hash for the
// conflicts (of a package name) that match version.
func appendConflictHashPart(dst []byte, conflicts []namedMatcher, version string) []byte {
	for _, conflict := range conflicts {
		if conflict.matches(version) {
			dst = append(dst, conflict.str...)
		}
	}

	return dst
}

// dependencyHasher appends what calculateDependencyHash returns, reusing
// its scratch space from one package to the next.
type dependencyHasher struct {
	// constraintString is (string) $constraint.
	constraintString func(semver.ConstraintInterface) string
	entries          []dependencyEntry
}

// dependencyEntry is an entry of calculateDependencyHash's $subhash.
type dependencyEntry struct {
	target     string
	constraint semver.ConstraintInterface
}

// appendHash appends calculateDependencyHash($p).
func (h *dependencyHasher) appendHash(hash []byte, p pkg.PackageInterface) []byte {
	start := len(hash)
	for _, section := range [...]struct {
		key   string
		links pkg.Links
	}{
		{"requires", p.Requires()},
		{"conflicts", p.Conflicts()},
		{"replaces", p.Replaces()},
		{"provides", p.Provides()},
	} {
		if section.links.Len() == 0 {
			continue
		}

		// start new hash section
		hash = append(hash, section.key...)
		hash = append(hash, ':')

		// $subhash[$link->getTarget()] = (string) $link->getConstraint(),
		// then ksort($subhash): in byte order, unless a target can be a
		// numeric key, when ksort() is left to do it.
		h.entries = h.entries[:0]
		for link := range section.links.Values() {
			target := link.Target()
			if target == "" || strings.IndexByte(numericKeyStart, target[0]) >= 0 {
				return appendDependencyHash(hash[:start], p, h.constraintString)
			}
			h.entries = append(h.entries, dependencyEntry{target: target, constraint: link.Constraint()})
		}
		// stable, so that of the entries of one target the last one, whose
		// constraint $subhash keeps, is the last of its run
		slices.SortStableFunc(h.entries, func(a, b dependencyEntry) int { return strings.Compare(a.target, b.target) })
		for i, entry := range h.entries {
			if i+1 < len(h.entries) && h.entries[i+1].target == entry.target {
				continue
			}
			hash = append(hash, entry.target...)
			hash = append(hash, '@')
			hash = append(hash, h.constraintString(entry.constraint)...)
		}
	}

	return hash
}

// numericKeyStart are the bytes an array key that PHP may treat as a
// number (or compare as one) can start with.
const numericKeyStart = "0123456789+-. \t\n\r\v\f"

// appendDependencyHash appends what calculateDependencyHash returns;
// constraintString is (string) $constraint. It follows the PHP code step by
// step, for the packages whose targets dependencyHasher leaves to ksort().
func appendDependencyHash(hash []byte, p pkg.PackageInterface, constraintString func(semver.ConstraintInterface) string) []byte {
	for _, section := range [...]struct {
		key   string
		links pkg.Links
	}{
		{"requires", p.Requires()},
		{"conflicts", p.Conflicts()},
		{"replaces", p.Replaces()},
		{"provides", p.Provides()},
	} {
		if section.links.Len() == 0 {
			continue
		}

		// start new hash section
		hash = append(hash, section.key...)
		hash = append(hash, ':')

		// To get the best dependency hash matches we should use Intervals::compactConstraint() here.
		// However, the majority of projects are going to specify their constraints already pretty
		// much in the best variant possible. In other words, we'd be wasting time here and it would actually hurt
		// performance more than the additional few packages that could be filtered out would benefit the process.
		subhash := make(map[string]string, section.links.Len())
		targets := make([]string, 0, section.links.Len())
		for link := range section.links.Values() {
			if _, ok := subhash[link.Target()]; !ok {
				targets = append(targets, link.Target())
			}
			subhash[link.Target()] = constraintString(link.Constraint())
		}

		// Sort for best result
		ksortStrings(targets)

		for _, target := range targets {
			hash = append(hash, target...)
			hash = append(hash, '@')
			hash = append(hash, subhash[target]...)
		}
	}

	return hash
}

// ksortStrings orders array keys as ksort() does (SORT_REGULAR): byte
// order, unless a key can be numeric.
func ksortStrings(keys []string) {
	numeric := false
	for _, k := range keys {
		if k == "" || strings.IndexByte(numericKeyStart, k[0]) >= 0 {
			numeric = true

			break
		}
	}
	if !numeric {
		slices.Sort(keys)

		return
	}

	arr := php.NewArray()
	for _, k := range keys {
		arr.Set(k, k)
	}
	php.Ksort(arr, php.SortRegular)
	keys = keys[:0]
	for k := range arr.All() {
		keys = append(keys, k.String())
	}
}

func (o *PoolOptimizer) markPackageForRemoval(id int) error {
	// We are not allowed to remove packages if they have been marked as irremovable
	if o.irremovablePackages.has(id) {
		return &util.LogicError{Message: "Attempted removing a package which was previously marked irremovable"}
	}

	o.packagesToRemove.add(id)

	return nil
}

// groupVersions is the $versions of keepPackageInGroup: version =>
// pretty version of the group's packages, default branch aliases replaced
// by the branch.
func groupVersions(pool *Pool, packageIDs []int32) *VersionMap {
	versions := repository.NewNameMap[string](len(packageIDs))
	for _, packageID := range packageIDs {
		groupPackage := pool.PackageByID(int(packageID))
		if alias, ok := groupPackage.(pkg.Alias); ok && groupPackage.PrettyVersion() == pkg.DefaultBranchAlias {
			groupPackage = alias.AliasOf()
		}
		versions.Set(groupPackage.Version(), groupPackage.PrettyVersion())
	}

	return versions
}

// keepPackageInGroup ports keepPackageInGroup; versions are the group's
// (groupVersions).
func (o *PoolOptimizer) keepPackageInGroup(p pkg.PackageInterface, packageName string, versions *VersionMap) {
	// Always record versions even if already kept — the package may appear in
	// groups for multiple names (own name + replacement names)
	o.recordRemovedVersionsForPackage(p, packageName, versions)

	// Already marked to keep — version recording done, skip unmarking/alias handling
	if !o.packagesToRemove.has(p.ID()) {
		return
	}

	o.unmarkPackageForRemoval(p)

	if alias, ok := p.(pkg.Alias); ok {
		aliasOf := alias.AliasOf()
		o.unmarkPackageForRemoval(aliasOf)
		o.recordRemovedVersionsForPackage(aliasOf, packageName, versions)
		for _, aliasPackage := range o.aliasesPerPackage[aliasOf.ID()] {
			o.unmarkPackageForRemoval(aliasPackage)
			o.recordRemovedVersionsForPackage(aliasPackage, packageName, versions)
		}

		return
	}

	for _, aliasPackage := range o.aliasesPerPackage[p.ID()] {
		o.unmarkPackageForRemoval(aliasPackage)
		o.recordRemovedVersionsForPackage(aliasPackage, packageName, versions)
	}
}

func (o *PoolOptimizer) unmarkPackageForRemoval(p pkg.PackageInterface) {
	o.packagesToRemove.remove(p.ID())
}

func (o *PoolOptimizer) recordRemovedVersionsForPackage(p pkg.PackageInterface, packageName string, versions *VersionMap) {
	if !hasName(p, packageName) {
		return
	}

	recorded, ok := o.removedVersionsByPackage[p]
	if !ok {
		recorded = &VersionMap{}
		o.removedVersionsByPackage[p] = recorded
	}
	for version, prettyVersion := range versions.All() {
		recorded.Set(version, prettyVersion)
	}
}

// requiredPackageNames ports getRequiredPackageNames: the names required
// by root, directly or through the requirements of the locked packages it
// requires. Packages being updated are not followed, as the update may
// pick a version which does not have the same requirements.
func requiredPackageNames(request *Request, lockedPackages []pkg.PackageInterface) map[string]bool {
	lockedPackagesPerName := map[string][]pkg.PackageInterface{}
	for _, p := range lockedPackages {
		for _, name := range p.Names(false) {
			lockedPackagesPerName[name] = append(lockedPackagesPerName[name], p)
		}
	}

	requiredNames := map[string]bool{}
	var names []string
	for name := range request.Requires().All() {
		names = append(names, name)
	}
	for len(names) > 0 {
		name := names[len(names)-1]
		names = names[:len(names)-1]
		if requiredNames[name] {
			continue
		}

		requiredNames[name] = true
		for _, p := range lockedPackagesPerName[name] {
			for link := range p.Requires().Values() {
				names = append(names, link.Target())
			}
		}
	}

	return requiredNames
}

func (o *PoolOptimizer) optimizeImpossiblePackagesAway(request *Request, pool *Pool) error {
	lockedPackages := request.LockedPackages()
	if len(lockedPackages) == 0 {
		return nil
	}

	type indexed struct {
		ids      []int
		packages map[int]pkg.PackageInterface
	}
	packageIndex := map[string]*indexed{}
	for _, p := range pool.Packages() {
		id := p.ID()

		// Do not remove irremovable packages
		if o.irremovablePackages.has(id) {
			continue
		}
		// Do not remove a package aliased by another package, nor aliases
		if _, aliased := o.aliasesPerPackage[id]; aliased {
			continue
		}
		if _, isAlias := p.(pkg.Alias); isAlias {
			continue
		}
		// Do not remove locked packages
		if request.IsFixedPackage(p) || request.IsLockedPackage(p) {
			continue
		}

		entry, ok := packageIndex[p.Name()]
		if !ok {
			entry = &indexed{packages: map[int]pkg.PackageInterface{}}
			packageIndex[p.Name()] = entry
		}
		if _, ok := entry.packages[id]; !ok {
			entry.ids = append(entry.ids, id)
		}
		entry.packages[id] = p
	}

	requiredPackageNames := requiredPackageNames(request, lockedPackages)

	for _, p := range lockedPackages {
		// Only a locked package required by root, directly or through other such locked packages, is sure to remain installed,
		// others may get uninstalled by the update so do not apply their requirements
		isUnusedPackage := true
		for _, packageName := range p.Names(false) {
			if requiredPackageNames[packageName] {
				isUnusedPackage = false

				break
			}
		}

		if isUnusedPackage {
			continue
		}

		for link := range p.Requires().Values() {
			entry, ok := packageIndex[link.Target()]
			if !ok {
				continue
			}

			linkConstraint := link.Constraint()
			for _, id := range entry.ids {
				requiredPkg, ok := entry.packages[id]
				if !ok {
					continue
				}
				if !semver.CompilingMatcher.Match(linkConstraint, semver.OpEQ, requiredPkg.Version()) {
					if err := o.markPackageForRemoval(id); err != nil {
						return err
					}
					delete(entry.packages, id)
				}
			}
		}
	}

	return nil
}

// hasName is in_array($name, $package->getNames(false), true): the name or
// a replaced name.
func hasName(p pkg.PackageInterface, name string) bool {
	if p.Name() == name {
		return true
	}
	for link := range p.Replaces().Values() {
		if link.Target() == name {
			return true
		}
	}

	return false
}

// extractConstraints ports extractRequireConstraintsPerPackage and
// extractConflictConstraintsPerPackage.
func (o *PoolOptimizer) extractConstraints(perPackage map[string]*constraintSet, packageName string, constraint semver.ConstraintInterface) {
	set, ok := perPackage[packageName]
	if !ok {
		set = &constraintSet{}
		perPackage[packageName] = set
	}
	expanded, ok := o.expanded[constraint]
	if !ok {
		expanded = expandDisjunctiveMultiConstraints(constraint)
		o.expanded[constraint] = expanded
	}
	for _, c := range expanded {
		set.Set(c.String(), c)
	}
}

// expandDisjunctiveMultiConstraints ports expandDisjunctiveMultiConstraints.
func expandDisjunctiveMultiConstraints(constraint semver.ConstraintInterface) []semver.ConstraintInterface {
	constraint = semver.Intervals.CompactConstraint(constraint)

	if multi, ok := constraint.(*semver.MultiConstraint); ok && multi.IsDisjunctive() {
		// No need to call ourselves recursively here because Intervals::compactConstraint() ensures that there
		// are no nested disjunctive MultiConstraint instances possible
		return multi.Constraints()
	}

	// Regular constraints and conjunctive MultiConstraints
	return []semver.ConstraintInterface{constraint}
}

// idSet is a set of the ids of a pool's packages, which run from 1 to the
// pool's count.
type idSet struct {
	member []bool
	n      int
}

func newIDSet(pool *Pool) idSet { return idSet{member: make([]bool, pool.Count()+1)} }

func (s *idSet) add(id int) {
	if !s.member[id] {
		s.member[id] = true
		s.n++
	}
}

func (s *idSet) remove(id int) {
	if s.member[id] {
		s.member[id] = false
		s.n--
	}
}

func (s *idSet) has(id int) bool { return s.member[id] }

func (s *idSet) len() int { return s.n }
