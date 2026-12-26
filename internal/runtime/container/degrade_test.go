package container

import (
	"errors"
	"fmt"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/image/tool"
)

func TestDegradeDiagnosticNamesTheFileAndWhatIsNotSet(t *testing.T) {
	for _, tc := range []struct {
		err         error
		level, want string
	}{
		{meta.ErrNoRuntime, "info", "x.sif has no CondaTainer metadata, so its PATH and variables are not set."},
		{fmt.Errorf("%w: header", tool.ErrCorrupt), "warn", "x.sif is damaged or not an overlay, so its PATH and variables are not set."},
		{errors.New("unsquashfs not found"), "warn", "Cannot read the metadata of x.sif, so its PATH and variables are not set: unsquashfs not found"},
	} {
		if got := degradeDiagnostic("/lab/images/x.sif", tc.err); got.Level != tc.level || got.Message != tc.want {
			t.Errorf("%v: %+v, want %s %q", tc.err, *got, tc.level, tc.want)
		}
	}
}
