package utils

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeLoginctl puts a loginctl and a busctl on PATH that answer from the environment, and logs enable-linger.
//   - FAKE_KILL is yes or no for the busctl property, and busctl fails when it is empty.
//   - FAKE_LINGER is what `show-user` prints.
//   - FAKE_ENABLE=ok makes `enable-linger` succeed.
func fakeLoginctl(t *testing.T) (enableLog string) {
	t.Helper()
	bin := t.TempDir()
	busctl := `#!/bin/sh
[ -n "$FAKE_KILL" ] || exit 1
[ "$FAKE_KILL" = yes ] && echo "b true" || echo "b false"
`
	if err := os.WriteFile(filepath.Join(bin, "busctl"), []byte(busctl), 0o755); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
case "$1" in
show-user) echo "$FAKE_LINGER" ;;
enable-linger) echo "$@" >> "$FAKE_LOG"; [ "$FAKE_ENABLE" = ok ] ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "loginctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	enableLog = filepath.Join(t.TempDir(), "enable.log")
	t.Setenv("PATH", bin)
	t.Setenv("FAKE_LOG", enableLog)
	return enableLog
}

func TestKeepAfterLogout(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		kill, linger, enable  string
		wantEnable            bool
		wantSays, wantNotSays []string
	}{
		{name: "found no", kill: "no", linger: "no", enable: "ok"},
		{name: "found yes, linger on", kill: "yes", linger: "yes", enable: "ok"},
		{name: "found yes, linger enabled", kill: "yes", linger: "no", enable: "ok", wantEnable: true,
			wantSays: []string{"Enabled linger", "the server will survive logout"}},
		{name: "found yes, enabling fails", kill: "yes", linger: "no", enable: "fail", wantEnable: true,
			wantSays: []string{"KillUserProcesses=yes", "Ask your sysadmin to run: loginctl enable-linger"}},
		{name: "not found, linger on", linger: "yes", enable: "ok"},
		{name: "not found, linger enabled", linger: "no", enable: "ok", wantEnable: true,
			wantSays: []string{"Enabled linger"}},
		{name: "not found, enabling fails", linger: "no", enable: "fail", wantEnable: true,
			wantSays:    []string{"Could not enable linger", "Ask your sysadmin to run: loginctl enable-linger"},
			wantNotSays: []string{"KillUserProcesses"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := fakeLoginctl(t)
			t.Setenv("FAKE_KILL", tc.kill)
			t.Setenv("FAKE_LINGER", tc.linger)
			t.Setenv("FAKE_ENABLE", tc.enable)
			got := captureStderr(t, func() { KeepAfterLogout("server") })
			data, _ := os.ReadFile(log)
			if enabled := strings.Contains(string(data), "enable-linger"); enabled != tc.wantEnable {
				t.Errorf("enable-linger run = %v, want %v", enabled, tc.wantEnable)
			}
			for _, s := range tc.wantSays {
				if !strings.Contains(got, s) {
					t.Errorf("output lacks %q:\n%s", s, got)
				}
			}
			for _, s := range tc.wantNotSays {
				if strings.Contains(got, s) {
					t.Errorf("output has %q:\n%s", s, got)
				}
			}
			if len(tc.wantSays) == 0 && got != "" {
				t.Errorf("wrote %q, want nothing", got)
			}
		})
	}
}

func TestKeepAfterLogoutIsSilentWithoutLoginctl(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if got := captureStderr(t, func() { KeepAfterLogout("proxy") }); got != "" {
		t.Errorf("wrote %q, want nothing", got)
	}
}
