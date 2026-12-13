package utils

import (
	"sort"
	"strings"
)

// CompareVersions orders two versions naturally: digit runs compare as numbers, the
// runs between them as text. It returns -1, 0 or 1. A leading v is ignored, and a prefix
// sorts below what extends it (1.16 < 1.16.0).
//
// A pre-release sorts below its own release. It starts at a dash and a letter, or at alpha,
// beta, dev or rc after a number, with or without a . or _ before it:
//
//	1.1.0-alpha < 1.1.0-beta < 1.1.0-rc1 < 1.1.0rc2 < 1.1.0
//
// Labels order alphabetically, so dev sorts by spelling, not meaning.
func CompareVersions(a, b string) int {
	ar, ap := splitPreRelease(TrimV(a))
	br, bp := splitPreRelease(TrimV(b))
	if c := compareParts(ar, br); c != 0 {
		return c
	}
	switch {
	case ap == bp:
		return 0
	case ap == "":
		return 1
	case bp == "":
		return -1
	}
	return compareParts(ap, bp)
}

// TrimV drops the v a version number may be written with: v1.2 is 1.2.
func TrimV(version string) string {
	if len(version) > 1 && version[0] == 'v' && isDigit(version[1]) {
		return version[1:]
	}
	return version
}

// preReleaseWords start a pre-release when they follow a number.
var preReleaseWords = []string{"alpha", "beta", "dev", "rc"}

// splitPreRelease splits a version into its release and its pre-release, without the separator in front of it.
//   - The pre-release is empty for a release.
//   - A dash and a digit are a build number, so 2026.06.0-242 is one release.
func splitPreRelease(version string) (release, pre string) {
	for i := 0; i < len(version); i++ {
		if version[i] == '-' && i+1 < len(version) && isLetter(version[i+1]) {
			return version[:i], version[i+1:]
		}
		if i == 0 || !isDigit(version[i-1]) {
			continue
		}
		start := i
		if version[i] == '.' || version[i] == '_' {
			start++
		}
		for _, word := range preReleaseWords {
			if len(version) >= start+len(word) && strings.EqualFold(version[start:start+len(word)], word) {
				return version[:i], version[start:]
			}
		}
	}
	return version, ""
}

// compareParts compares two versions with no pre-release: digit runs as numbers, the text between them as text, and a prefix below what extends it.
func compareParts(a, b string) int {
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		if i == len(a) {
			return -1
		}
		if j == len(b) {
			return 1
		}

		si, sj := i, j
		for i < len(a) && !isDigit(a[i]) {
			i++
		}
		for j < len(b) && !isDigit(b[j]) {
			j++
		}
		if c := strings.Compare(a[si:i], b[sj:j]); c != 0 {
			return c
		}

		si, sj = i, j
		for i < len(a) && isDigit(a[i]) {
			i++
		}
		for j < len(b) && isDigit(b[j]) {
			j++
		}
		if c := compareDigits(a[si:i], b[sj:j]); c != 0 {
			return c
		}
	}
	return 0
}

// compareDigits compares two digit runs as numbers of any length: once leading
// zeros are gone the longer run is the larger number.
func compareDigits(a, b string) int {
	a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}

func isDigit(c byte) bool  { return c >= '0' && c <= '9' }
func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// SortVersionsDescending sorts version strings in descending natural order.
//   - Segments are split on ".", "-", or "_" and compared numerically when both segments are integers, otherwise lexicographically.
//   - The highest version comes first.
func SortVersionsDescending(values []string) []string {
	result := make([]string, len(values))
	copy(result, values)
	sort.Slice(result, func(i, j int) bool {
		return CompareVersions(result[i], result[j]) > 0
	})
	return result
}
