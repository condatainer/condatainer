package module

import "strings"

// Admit reports whether a candidate whose name matches may be taken, such as by the type of its overlay.
type Admit func(name string) (bool, error)

// Pool is one set of candidates a name completes over.
type Pool struct {
	// Has reports that dep, as written, names a candidate. A nil Has names none.
	Has func(dep Dep) (bool, error)
	// Versions lists the versions below a name. Which of them a shorter name completes to is Have.Newest's rule.
	Versions Have
	// Confirm reports whether a completed name is a candidate after all. A nil Confirm accepts it.
	Confirm func(name string) (bool, error)
	// Admit is asked for each candidate of the pool whose name matches, in preference order, until one passes. A nil Admit takes every one.
	Admit Admit
}

// Match is what Complete found.
type Match struct {
	// Name is the full name, with no min= or max=.
	Name string
	// Pool is the index of the pool that answered.
	Pool int
	// Exact reports that the dep named the candidate as written.
	Exact bool
}

// Complete finds the candidate a dep means: as written, and then under distro/ when nothing matched.
//   - Each of the two is tried exact first, then as an app, name or name/version, then as an os, distro/name or distro/name/version. Every pool answers a step before the next step starts.
//   - min= and max= bound what each step reaches. The exact step asks a pool for the name with no range, and takes it when the range admits that version. type= is left to each pool's Admit.
//   - The distro is prepended only to a name with at most one slash: using the name as written is not a guess, a distro is.
func Complete(want Dep, distro string, pools ...Pool) (Match, bool, error) {
	if m, found, err := completeAs(want, pools); found || err != nil {
		return m, found, err
	}
	name := want.NameVersion()
	if distro == "" || strings.Count(name, "/") > 1 {
		return Match{}, false, nil
	}
	under := splitDep(distro+"/"+name, want.Min, want.Max)
	return completeAs(under, pools)
}

// completeAs is Complete for one spelling of the name.
func completeAs(want Dep, pools []Pool) (Match, bool, error) {
	name := want.NameVersion()
	asked := Dep{Name: want.Name, Version: want.Version, Type: want.Type}
	exact := !want.Ranged() || want.Version != "" && want.Satisfies(want.Version)
	for i, p := range pools {
		if p.Has == nil || !exact {
			continue
		}
		ok, err := p.Has(asked)
		if err == nil && ok && p.Admit != nil {
			ok, err = p.Admit(name)
		}
		if err != nil {
			return Match{}, false, err
		}
		if ok {
			return Match{Name: name, Pool: i, Exact: true}, true, nil
		}
	}

	var steps []Dep
	slashes := strings.Count(name, "/")
	if slashes <= 1 {
		steps = append(steps, splitDep(name, want.Min, want.Max))
	}
	if parts := strings.SplitN(name, "/", 3); slashes >= 1 && slashes <= 2 {
		os := Dep{Name: parts[0] + "/" + parts[1], Min: want.Min, Max: want.Max}
		if len(parts) == 3 {
			os.Version = parts[2]
		}
		steps = append(steps, os)
	}
	for _, step := range steps {
		for i, p := range pools {
			version, err := p.Versions.newest(step, p.Admit)
			if err != nil {
				return Match{}, false, err
			}
			if version == "" {
				continue
			}
			full := step.Name + "/" + version
			if p.Confirm != nil {
				ok, err := p.Confirm(full)
				if err != nil {
					return Match{}, false, err
				}
				if !ok {
					continue
				}
			}
			return Match{Name: full, Pool: i}, true, nil
		}
	}
	return Match{}, false, nil
}

// splitDep reads name as ParseDep does, its last part the version, with the given bounds.
func splitDep(name, lo, hi string) Dep {
	d := Dep{Name: name, Min: lo, Max: hi}
	if i := strings.LastIndex(name, "/"); i >= 0 {
		d.Name, d.Version = name[:i], name[i+1:]
	}
	return d
}

// ShortForm is the name a person types for name under distro: bare when it sits directly below distro, unchanged otherwise.
//   - It is the inverse of the distro step of Complete.
func ShortForm(distro, name string) string {
	if distro == "" {
		return name
	}
	if bare, ok := strings.CutPrefix(name, distro+"/"); ok && bare != "" {
		return bare
	}
	return name
}
