package cmd

import (
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/config"
)

// A removed setting is shown with the value it had, so it can be set again.
func TestConfigRemoveShowsTheOldValue(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	path, err := config.GetUserConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	saved := setLayer
	t.Cleanup(func() { setLayer = saved })
	for _, tc := range []struct {
		key    string
		stored any
		want   string
	}{
		{"build.mem", "32G", "Removed build.mem = 32G (user layer)"},
		{"build.ncpu", "8", "Removed build.ncpu = 8 (user layer)"},
		{"bind", []string{"/a", "/b"}, "Removed /a, /b from bind (user layer)"},
	} {
		if err := config.UpdateConfigKey(path, tc.key, tc.stored); err != nil {
			t.Fatal(err)
		}
		out, err := captureStderr(t, "config", "remove", tc.key, "-l", "user")
		if err != nil {
			t.Fatalf("%s: %v", tc.key, err)
		}
		if !strings.Contains(out, tc.want) {
			t.Errorf("%s: printed %q, want %q", tc.key, out, tc.want)
		}
	}
}
