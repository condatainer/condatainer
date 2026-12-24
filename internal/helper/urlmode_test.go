package helper

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/settings/settingstest"
)

func TestResolveURLMode(t *testing.T) {
	for _, tc := range []struct {
		key, declared, want string
		refused             bool
	}{
		{HelperURLAuto, "", URLModeSubdomain, false},
		{HelperURLAuto, URLModeSubdomain, URLModeSubdomain, false},
		{HelperURLAuto, URLModeStrip, URLModeStrip, false},
		{HelperURLAuto, URLModeBase, URLModeBase, false},
		{HelperURLPath, URLModeBase, URLModeBase, false},
		{HelperURLPath, "", "", true},
		{HelperURLPath, URLModeSubdomain, "", true},
		{HelperURLSubdomain, URLModeStrip, URLModeSubdomain, false},
		{HelperURLSubdomain, URLModeBase, URLModeSubdomain, false},
	} {
		settingstest.Override(t, "server.helper_url", tc.key)
		got, err := resolveURLMode("code-server", tc.declared)
		if tc.refused != errors.Is(err, ErrNoPathMode) || got != tc.want {
			t.Errorf("server.helper_url=%s, declared %q: got %q, err %v; want %q, refused %v", tc.key, tc.declared, got, err, tc.want, tc.refused)
		}
	}
}

func TestBasePathIsExportedOnlyForAPathRun(t *testing.T) {
	for _, tc := range []struct {
		mode string
		want bool
	}{{"", false}, {URLModeSubdomain, false}, {URLModeStrip, true}, {URLModeBase, true}} {
		body := buildHelperCommandBody("/opt/cnt/condatainer", "code-1", "code", "/w", "/w/state", time.Hour, nil, nil, "true", nil, false, tc.mode)
		line := "export CNT_HELPER_BASE_PATH=/h/code-1\n"
		if got := strings.Contains(body, line); got != tc.want {
			t.Errorf("mode %q: exports the prefix = %v, want %v", tc.mode, got, tc.want)
		}
	}
}

func TestPlanRunFixesTheURLModeAtSubmit(t *testing.T) {
	installOverlays(t, "ubuntu24--base.sqf")
	strip := writeHelper(t, "#!/bin/bash\n#TIME: 1h\n#URL_MODE: strip\n")
	plain := writeHelper(t, "#!/bin/bash\n#TIME: 1h\n")
	plan := func(key, script string) (*RunPlan, error) {
		settingstest.Override(t, "server.helper_url", key)
		return PlanRun(t.Context(), RunOptions{ScriptName: "demo", ScriptPath: script, CWD: t.TempDir(), NoSubmit: true})
	}
	for _, tc := range []struct{ key, script, want string }{
		{HelperURLAuto, strip, URLModeStrip},
		{HelperURLAuto, plain, URLModeSubdomain},
		{HelperURLSubdomain, strip, URLModeSubdomain},
		{HelperURLPath, strip, URLModeStrip},
	} {
		p, err := plan(tc.key, tc.script)
		if err != nil || p.URLMode != tc.want {
			t.Errorf("server.helper_url=%s: URLMode = %v, err = %v; want %q", tc.key, p, err, tc.want)
		}
	}
	if _, err := plan(HelperURLPath, plain); !errors.Is(err, ErrNoPathMode) {
		t.Errorf("path with a helper that has no path mode: err = %v, want ErrNoPathMode", err)
	}
}
