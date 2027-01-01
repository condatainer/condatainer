package notation

import (
	"errors"
	"testing"
)

// A flag is on when its line is present, bare or true, off when it is false, and refuses any other value.
func TestFlag(t *testing.T) {
	var h struct {
		Writable  Flag `key:"#WRITABLE"`
		Singleton Flag `key:"#SINGLETON"`
	}
	if _, err := DecodeHeader([]byte("#!/bin/bash\n#WRITABLE:\n#SINGLETON: true\n"), &h); err != nil || !h.Writable || !h.Singleton {
		t.Errorf("got %+v, %v; want both on", h, err)
	}
	var off struct {
		Writable Flag `key:"#WRITABLE"`
	}
	if _, err := DecodeHeader([]byte("#!/bin/bash\n"), &off); err != nil || off.Writable {
		t.Errorf("an absent flag: %+v, %v", off, err)
	}
	if _, err := DecodeHeader([]byte("#!/bin/bash\n#WRITABLE: false\n"), &off); err != nil || off.Writable {
		t.Errorf("#WRITABLE: false: %+v, %v; want off", off, err)
	}
	if _, err := DecodeHeader([]byte("#!/bin/bash\n#WRITABLE: no\n"), &off); !errors.Is(err, ErrValue) {
		t.Errorf("#WRITABLE: no: err = %v, want ErrValue", err)
	}
}
