package notation

import (
	"errors"
	"testing"
)

// A flag is on when its line is present, bare or true, and refuses any other value.
func TestFlag(t *testing.T) {
	var h struct {
		Writable Flag `key:"#WRITABLE"`
		Fakeroot Flag `key:"#FAKEROOT"`
	}
	if err := DecodeHeader([]byte("#!/bin/bash\n#WRITABLE:\n#FAKEROOT: true\n"), &h); err != nil || !h.Writable || !h.Fakeroot {
		t.Errorf("got %+v, %v; want both on", h, err)
	}
	var off struct {
		Writable Flag `key:"#WRITABLE"`
	}
	if err := DecodeHeader([]byte("#!/bin/bash\n"), &off); err != nil || off.Writable {
		t.Errorf("an absent flag: %+v, %v", off, err)
	}
	if err := DecodeHeader([]byte("#!/bin/bash\n#WRITABLE: false\n"), &off); !errors.Is(err, ErrValue) {
		t.Errorf("#WRITABLE: false: err = %v, want ErrValue", err)
	}
}
