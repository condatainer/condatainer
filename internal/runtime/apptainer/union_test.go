package apptainer

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeUnionHost writes an apptainer that prints a build configuration, and for any other command its arguments and the settings file it was given.
func writeUnionHost(t *testing.T, path, suid string) {
	t.Helper()
	root := t.TempDir()
	tools := filepath.Join(root, "apptainer", "bin")
	conf := filepath.Join(root, "apptainer.conf")
	script := "#!/bin/sh\n[ \"$1\" = -q ] && shift\ncase \"$1\" in\nbuildcfg) echo LIBEXECDIR=" + root + "; echo APPTAINER_CONF_FILE=" + conf + "; echo APPTAINER_SUID_INSTALL=" + suid +
		" ;;\n--version) echo 'apptainer version 1.5.3' ;;\n--config) echo \"$@\"; cat \"$2\" ;;\n*) echo \"$@\" ;;\nesac\n"
	for dir, files := range map[string]map[string]string{
		tools:              {"fuse-overlayfs": "#!/bin/sh\n"},
		root:               {"apptainer.conf": "max loop devices = 7\nenable overlay = yes\nenable underlay = yes\n"},
		filepath.Dir(path): {filepath.Base(path): script, "micromamba": "#!/bin/sh\n"},
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, text := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// A launch that needs the union gets a copy of apptainer's settings with fuse-overlayfs as the overlay driver, which is gone when it ends.
func TestExecMountsThroughFuseOverlayfsOnlyForAUnion(t *testing.T) {
	dir := withLibexecTier(t)
	resetApptainerState(t)
	tmp := t.TempDir()
	t.Setenv("CNT_TMPDIR", tmp)
	t.Setenv("APPTAINER_CONFIG_FILE", "")
	writeUnionHost(t, filepath.Join(dir, "bin", "apptainer"), "0")

	run := func(need Need) string {
		t.Helper()
		bin, err := Resolve(need)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := Exec(context.Background(), "base.sqf", []string{"true"}, &ExecOptions{Bin: bin, Stdout: &out}); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}

	got := run(Need{Overlays: true, Union: true})
	for _, want := range []string{"--config ", " exec base.sqf true", "max loop devices = 7", "enable overlay = driver", "enable underlay = yes"} {
		if !strings.Contains(got, want) {
			t.Errorf("a union launch has no %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "enable overlay = yes") {
		t.Errorf("the kernel's overlay is still allowed:\n%s", got)
	}
	if left, _ := filepath.Glob(filepath.Join(tmp, "*", "*.conf")); len(left) > 0 {
		t.Errorf("settings files left behind: %v", left)
	}
	if got := run(overlays); strings.Contains(got, "--config") {
		t.Errorf("a launch without a read-only .img got its own settings:\n%s", got)
	}
}

// A setuid host apptainer refuses a settings file, so libexec's replaces it for a union. Without libexec's, the host's is used as it is.
func TestResolveReplacesASetuidHostForAUnion(t *testing.T) {
	union := Need{Overlays: true, Union: true}
	dir := withLibexecTier(t)
	resetApptainerState(t)
	t.Setenv("APPTAINER_CONFIG_FILE", "")
	toolchain := filepath.Join(dir, "bin", "apptainer")
	writeUnionHost(t, toolchain, "0")

	setuid, plain := filepath.Join(t.TempDir(), "apptainer"), filepath.Join(t.TempDir(), "apptainer")
	writeUnionHost(t, setuid, "1")
	writeUnionHost(t, plain, "0")

	for _, c := range []struct {
		name, host, want string
		need             Need
		settings         bool
	}{
		{"setuid", setuid, toolchain, union, true},
		{"setuid, no read-only .img", setuid, setuid, overlays, false},
		{"not setuid", plain, plain, union, true},
	} {
		systemApptainer(t, c.host)
		bin, err := Resolve(c.need)
		if err != nil || bin.Path != c.want || (bin.UnionSettings != "") != c.settings {
			t.Errorf("%s: Resolve = %+v, %v; want %q", c.name, bin, err, c.want)
		}
	}

	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	systemApptainer(t, setuid)
	if bin, err := Resolve(union); err != nil || bin.Path != setuid || bin.UnionSettings != "" {
		t.Errorf("no toolchain: Resolve = %+v, %v; want the host's without settings", bin, err)
	}
}
