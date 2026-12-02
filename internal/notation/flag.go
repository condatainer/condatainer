package notation

import "github.com/condatainer/condatainer/internal/utils"

// Flag is a header that is on when its line is present: written bare, or with the value true.
//   - Any other value is refused, so `false` cannot read as on.
type Flag bool

func (f *Flag) UnmarshalText(b []byte) error {
	switch string(b) {
	case "", "true":
		*f = true
		return nil
	}
	return utils.Accepting(utils.Refuse(ErrValue, "%q is not a flag value", b), "; a flag is written bare, or as true")
}
