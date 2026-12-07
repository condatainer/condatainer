package notation

import (
	"errors"
	"testing"

	"github.com/condatainer/condatainer/internal/lifecycle"
)

func TestMinVersion(t *testing.T) {
	old := lifecycle.Client
	t.Cleanup(func() { lifecycle.Client = old })
	for _, tc := range []struct {
		client, text, min, warning, err string
		category                        error
	}{
		{client: "1.1.0", text: "#DESC: a\n"},
		{client: "1.2.0", text: "#MIN_VERSION: 1.2.0 ## for the new option\n", min: "1.2.0"},
		{client: "1.1.0", text: "#DESC: a\n#MIN_VERSION: 1.2.0\n", min: "1.2.0", err: "line 2: #MIN_VERSION: needs CondaTainer 1.2.0 or newer; this is 1.1.0", category: ErrNewer},
		{client: "1.1.0+abc", text: "#MIN_VERSION: 1.2.0\n", min: "1.2.0", warning: "line 1: #MIN_VERSION: needs CondaTainer 1.2.0 or newer; this is a local build of 1.1.0"},
		{client: "1.1.0", text: "#MIN_VERSION: v1.2.0\n", err: `line 1: #MIN_VERSION: "v1.2.0" is not a version; write digits and dots, such as 1.2.0`, category: ErrValue},
		{client: "1.1.0", text: "#MIN_VERSION:\n", err: "line 1: #MIN_VERSION: no value is given", category: ErrValue},
		{client: "1.1.0", text: "echo\n#MIN_VERSION: 9.0\n"},
	} {
		lifecycle.Client = tc.client
		min, warning, err := MinVersion([]byte(tc.text))
		got := struct{ warning, err string }{}
		if warning != nil {
			got.warning = warning.Error()
		}
		if err != nil {
			got.err = err.Error()
		}
		if min != tc.min || got.warning != tc.warning || got.err != tc.err || (tc.category != nil && !errors.Is(err, tc.category)) {
			t.Errorf("%q at %s = %q, warning %q, err %q; want %q, %q, %q", tc.text, tc.client, min, got.warning, got.err, tc.min, tc.warning, tc.err)
		}
	}
}
