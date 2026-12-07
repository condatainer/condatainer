// Package lifecycle holds the releases at which a name was added, deprecated and retired, the check every such record passes, and the running client's own release.
package lifecycle

import (
	"errors"
	"fmt"
	"regexp"

	"github.com/condatainer/condatainer/internal/utils"
)

var (
	// ErrVersion is a release that is not a version.
	ErrVersion = errors.New("not a version")
	// ErrOrder is releases that come in the wrong order.
	ErrOrder = errors.New("releases out of order")
)

// Client is the running client's release, set when the program starts. It is empty where nothing sets it.
var Client string

// Record is the lifecycle of one name. Each release is optional.
type Record struct {
	AddedIn      string // the release that introduced the name
	DeprecatedIn string // the release after which the name warns
	RetiredIn    string // the release that stops the name working
}

// version is digits joined by dots, with an optional pre-release label.
var version = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*(-[A-Za-z][0-9A-Za-z.]*)?$`)

// Check reports the first release that does not parse or is out of order.
//   - AddedIn is no later than DeprecatedIn.
//   - RetiredIn is later than DeprecatedIn.
func (r Record) Check() error {
	for _, rel := range []struct{ field, value string }{{"AddedIn", r.AddedIn}, {"DeprecatedIn", r.DeprecatedIn}, {"RetiredIn", r.RetiredIn}} {
		if rel.value != "" && !version.MatchString(rel.value) {
			return fmt.Errorf("%w: %s %q", ErrVersion, rel.field, rel.value)
		}
	}
	if r.AddedIn != "" && r.DeprecatedIn != "" && utils.CompareVersions(r.AddedIn, r.DeprecatedIn) > 0 {
		return fmt.Errorf("%w: AddedIn %s is later than DeprecatedIn %s", ErrOrder, r.AddedIn, r.DeprecatedIn)
	}
	if r.DeprecatedIn != "" && r.RetiredIn != "" && utils.CompareVersions(r.RetiredIn, r.DeprecatedIn) <= 0 {
		return fmt.Errorf("%w: RetiredIn %s is not later than DeprecatedIn %s", ErrOrder, r.RetiredIn, r.DeprecatedIn)
	}
	return nil
}

// Retired reports whether the release a record retires the name at is reached by v. A record with no RetiredIn never retires.
func (r Record) Retired(v string) bool {
	return r.RetiredIn != "" && utils.CompareVersions(v, r.RetiredIn) >= 0
}
