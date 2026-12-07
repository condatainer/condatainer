package units

import (
	"errors"
	"time"
)

// Size is a size a person typed, in MB, read as ParseSizeInput reads it.
type Size int64

// UnmarshalText reads a size as ParseSizeInput does. An empty value is refused, since a value written is never unset.
func (s *Size) UnmarshalText(text []byte) error {
	mb, err := ParseSizeInput(string(text))
	if err == nil && mb == 0 {
		err = errEmpty
	}
	if err != nil {
		return err
	}
	*s = Size(mb)
	return nil
}

// String writes the size as text UnmarshalText reads back.
func (s Size) String() string { return FormatSizeInput(int64(s)) }

// Duration is a time a person typed, read as ParseTimeInput reads it.
type Duration time.Duration

// UnmarshalText reads a time as ParseTimeInput does. An empty value is refused, since a value written is never unset.
func (d *Duration) UnmarshalText(text []byte) error {
	v, err := ParseTimeInput(string(text))
	if err == nil && v == 0 {
		err = errEmpty
	}
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}

// String writes the time as HH:MM:SS, which UnmarshalText reads back.
func (d Duration) String() string { return FormatHMS(time.Duration(d)) }

var errEmpty = errors.New("no value is given")
