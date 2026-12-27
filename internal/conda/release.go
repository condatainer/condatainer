package conda

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/module"
)

var (
	// ErrNoRelease reports that no listed version answers a dependency.
	ErrNoRelease = errors.New("no matching version")
	// ErrNoPackage reports that no channel carries the package.
	ErrNoPackage = errors.New("no conda channel has it")
)

// Versions lists the versions of the first configured channel that has the package to install, newest first. A package no channel carries is ErrNoPackage. Tests replace it.
var Versions = func(ctx context.Context, name string) ([]string, error) {
	results, _, err := SearchCondaPackages(ctx, name, Channels(), false, 0)
	if err != nil {
		return nil, err
	}
	// An install takes the name as typed, so one in another letter case is a miss.
	if len(results) == 0 || results[0].Name != name {
		return nil, ErrNoPackage
	}
	return results[0].Versions, nil
}

// Pool is the listed versions of one package as a module.Pool, so Conda is one more place module.Complete looks.
//   - A version written in full and listed is a candidate as written.
//   - Only the package's own name has versions.
func Pool(name string, versions []string) module.Pool {
	return module.Pool{
		Has: func(d module.Dep) (bool, error) {
			return d.Name == name && d.Version != "" && slices.Contains(versions, d.Version), nil
		},
		Versions: func(n string) []string {
			if n == name {
				return versions
			}
			return nil
		},
	}
}

// preRelease matches a Conda version that is a pre-release: 2.6.0rc1, 4.7.0b3, 1.0.dev2.
//   - An a or b needs a number on both sides that fills its part of the version. 2.7.11b is a patch release, and b853a93 a commit.
var preRelease = regexp.MustCompile(`(?i)[0-9][._]?(?:alpha|beta|dev|rc)|(?:^|[._])[0-9]+[._]?[ab][0-9]+(?:$|[._+])`)

// Release returns the version of dep.Name among versions that dep means, by the rules module.Complete applies to installed overlays and recipes.
//   - A pre-release is taken only when no release answers, so one written in full still resolves to itself.
//   - Nothing listed answering it is ErrNoRelease.
func Release(dep module.Dep, versions []string) (string, error) {
	releases := slices.DeleteFunc(slices.Clone(versions), preRelease.MatchString)
	for _, listed := range [][]string{releases, versions} {
		m, found, err := module.Complete(dep, "", Pool(dep.Name, listed))
		if err != nil {
			return "", err
		}
		if found {
			return strings.TrimPrefix(m.Name, dep.Name+"/"), nil
		}
	}
	return "", ErrNoRelease
}
