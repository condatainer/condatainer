package notation

import "github.com/condatainer/condatainer/internal/utils"

// Flag is a header that is on when its line is present, written bare or as true, and off when it is written as false.
//   - Any other value is refused.
type Flag bool

func (f *Flag) UnmarshalText(b []byte) error {
	switch string(b) {
	case "", "true":
		*f = true
		return nil
	case "false":
		*f = false
		return nil
	}
	return utils.Accepting(utils.Refuse(ErrValue, "%q is not a flag value", b), "; a flag is written bare, or as true or false")
}
