package module

import (
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/utils"
)

// Have reports the versions directly below a name that a caller has: what an image directory holds, what recipes offer, what a project pins.
//   - It answers with versions, not with a verdict, so that every caller applies one rule.
type Have func(name string) []string

// HaveFrom adapts a map keyed by name/version, such as an overlay scan or a lock's pins, to Have.
func HaveFrom[V any](entries map[string]V) Have {
	return func(name string) []string {
		prefix := name + "/"
		var out []string
		for key := range entries {
			version, ok := strings.CutPrefix(key, prefix)
			if !ok || version == "" || strings.Contains(version, "/") {
				continue
			}
			out = append(out, version)
		}
		return out
	}
}

// ListOf is a Have over versions already listed for one name.
func ListOf(versions []string) Have { return func(string) []string { return versions } }

// NumberedVersion reports whether version starts with a digit, or a v and a digit: the ones a shorter name may complete to.
func NumberedVersion(version string) bool {
	version = strings.TrimPrefix(version, "v")
	return version != "" && isDigit(version[0])
}

// Released keeps the numbered versions of h.
//   - A name that ends in a label, such as grch38/genome/gencode, is written in full and never completed from grch38/genome.
func (h Have) Released() Have {
	return func(name string) []string {
		if h == nil {
			return nil
		}
		var out []string
		for _, version := range h(name) {
			if NumberedVersion(version) {
				out = append(out, version)
			}
		}
		return out
	}
}

// Newest returns the newest version h reports for dep.Name that dep admits, or "".
//   - A version that is not numbered answers only when dep writes it in full.
func (h Have) Newest(dep Dep) string {
	version, _ := h.newest(dep, nil)
	return version
}

// newest is Newest among the versions admit accepts, asked newest first until one passes. A nil admit accepts every version.
func (h Have) newest(dep Dep, admit Admit) (string, error) {
	if h == nil {
		return "", nil
	}
	candidates := slices.Clone(h(dep.Name))
	slices.SortStableFunc(candidates, func(a, b string) int { return utils.CompareVersions(b, a) })
	for _, v := range candidates {
		if !dep.Satisfies(v) || v != dep.Version && !NumberedVersion(v) {
			continue
		}
		if admit == nil {
			return v, nil
		}
		ok, err := admit(dep.Name + "/" + v)
		if err != nil {
			return "", err
		}
		if ok {
			return v, nil
		}
	}
	return "", nil
}
