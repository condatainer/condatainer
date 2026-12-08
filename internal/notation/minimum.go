package notation

import (
	"errors"
	"fmt"
	"strings"

	"github.com/condatainer/condatainer/internal/lifecycle"
	"github.com/condatainer/condatainer/internal/utils"
)

// MinVersionKey is the header that names the oldest client a file is for.
const MinVersionKey = "#MIN_VERSION"

// ErrNewer is a file, or an entry, that needs a newer client.
var ErrNewer = errors.New("needs a newer client")

// MinVersion reads the minimum release of text's header block. A reader calls it before it reads anything else.
//   - min is the value, or "" when there is none or it is not a version.
//   - err is a value that is not a version, or a minimum above the client. The reader reports it alone.
//   - warning is a minimum above a local build, which reads the file all the same.
func MinVersion(text []byte) (min string, warning *Error, err error) {
	for _, a := range Scan(text) {
		if a.Key != MinVersionKey {
			continue
		}
		fail := func(err error) error { return &Error{Key: a.Key, Line: a.Line, Err: err} }
		value, err := Text(a)
		switch {
		case err != nil:
			return "", nil, err
		case value == "":
			return "", nil, fail(utils.Refuse(ErrValue, "no value is given"))
		case !lifecycle.IsMinimum(value):
			return "", nil, fail(utils.Accepting(utils.Refuse(ErrValue, "%q is not a version", value), "; write digits and dots, such as 1.2.0"))
		}
		switch lifecycle.Against(value) {
		case lifecycle.Below:
			return value, nil, fail(NeedsNewer(value))
		case lifecycle.BelowLocal:
			release, _, _ := strings.Cut(lifecycle.Client, "+")
			return value, &Error{Key: a.Key, Line: a.Line, Err: fmt.Errorf("needs CondaTainer %s or newer; this is a local build of %s", value, release)}, nil
		}
		return value, nil, nil
	}
	return "", nil, nil
}

// NeedsNewer is the refusal of what needs release min, which the client is below.
func NeedsNewer(min string) error {
	return utils.Refuse(ErrNewer, "needs CondaTainer %s or newer; this is %s", min, lifecycle.Client)
}
