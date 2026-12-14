package conda

import (
	"errors"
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

// Versions lists the versions of the first configured channel that carries the package, newest first. A package no channel carries is ErrNoPackage. Tests replace it.
var Versions = func(name string) ([]string, error) {
	results, _, err := SearchCondaPackages(name, Channels(), false, 0)
	if err != nil {
		return nil, err
	}
	if len(results) == 0 {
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

// Release returns the version of dep.Name among versions that dep means, by the rules module.Complete applies to installed overlays and recipes.
// Nothing listed answering it is ErrNoRelease.
func Release(dep module.Dep, versions []string) (string, error) {
	m, found, err := module.Complete(dep, "", Pool(dep.Name, versions))
	if err != nil {
		return "", err
	}
	if !found {
		return "", ErrNoRelease
	}
	return strings.TrimPrefix(m.Name, dep.Name+"/"), nil
}
