package lifecycle

import (
	"regexp"
	"strings"

	"github.com/condatainer/condatainer/internal/utils"
)

// Client is the running client's release, set when the program starts. It is empty where nothing sets it.
var Client string

// Standing is how the running client stands against a minimum release.
type Standing int

const (
	Meets      Standing = iota // the client is that release or a later one
	Below                      // the client is older
	BelowLocal                 // an older local build, which is told and not stopped
)

// minimum is digits joined by dots.
var minimum = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*$`)

// IsMinimum reports whether v can be a minimum release: digits and dots, with no label.
func IsMinimum(v string) bool { return minimum.MatchString(v) }

// Release is Client without its pre-release label and build suffix, or "" where nothing sets it.
func Release() string {
	release, _, _ := strings.Cut(Client, "+")
	release, _, _ = strings.Cut(release, "-")
	return release
}

// Covers reports whether a file whose minimum is min asks for release need or a later one. A trailing .0 says nothing, so 1.2 covers 1.2.0.
func Covers(min, need string) bool {
	short := func(v string) string {
		for strings.HasSuffix(v, ".0") {
			v = strings.TrimSuffix(v, ".0")
		}
		return v
	}
	return min != "" && utils.CompareVersions(short(min), short(need)) >= 0
}

// Against compares Client with the minimum release min.
//   - A pre-release label of the client is dropped, so 1.2.0-rc1 meets 1.2.0.
//   - A local build carries a + suffix. Below min it is BelowLocal.
//   - An empty Client meets every minimum.
func Against(min string) Standing {
	release, local := Release(), strings.Contains(Client, "+")
	switch {
	case release == "" || utils.CompareVersions(release, min) >= 0:
		return Meets
	case local:
		return BelowLocal
	}
	return Below
}
