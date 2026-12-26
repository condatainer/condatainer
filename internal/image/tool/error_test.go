package tool

import (
	"errors"
	"os/exec"
	"testing"
)

func TestErrorSaysWhatFailedAndWhatTheToolPrinted(t *testing.T) {
	_, failed := exec.Command("sh", "-c", "echo 'No space left on device' >&2; exit 3").Output()
	for _, tc := range []struct {
		err  Error
		want string
	}{
		{Error{Op: "resize", Tool: "resize2fs", Path: "/lab/x/env.img", Output: "resize2fs 1.47\n\n  too small\n", BaseErr: failed},
			"cannot resize env.img: resize2fs failed: exit status 3\n  resize2fs 1.47\n  too small"},
		{Error{Op: "read", Tool: "tune2fs", Path: "/lab/x/env.img", BaseErr: failed},
			"cannot read env.img: tune2fs failed: exit status 3\n  No space left on device"},
		{Error{Op: "read", Tool: "tune2fs", Path: "/lab/x/env.img", BaseErr: errors.New("tune2fs not found")},
			"cannot read env.img: tune2fs not found"},
	} {
		if got := tc.err.Error(); got != tc.want {
			t.Errorf("Error() = %q, want %q", got, tc.want)
		}
	}
}
