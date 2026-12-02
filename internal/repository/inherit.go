package repository

// StateInheritor is a repository that can take on what a repository of
// the same configuration, in a Composer instance built earlier in the same
// run, learnt from its servers, so that building Composer again (after a
// command rewrote composer.json) asks them nothing twice. It is maestro's
// own (deliberate deviation 3, speed).
type StateInheritor interface {
	// InheritState takes on previous's state when previous is a
	// repository of the same configuration, and reports whether it was.
	InheritState(previous RepositoryInterface) bool
}

// InheritStates lets each repository of repos inherit the state of the
// repository of previous that has the same configuration, if any.
func InheritStates(repos, previous []RepositoryInterface) {
	for _, r := range repos {
		inheritor, ok := r.(StateInheritor)
		if !ok {
			continue
		}
		for _, p := range previous {
			if inheritor.InheritState(p) {
				break
			}
		}
	}
}
