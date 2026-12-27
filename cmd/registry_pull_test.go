package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/testenv"
)

func TestRegistryPullDestination(t *testing.T) {
	// The root dir is cached per process, so which tier is writable cannot be
	// pinned from here; the destination is asserted against whichever one is.
	images, err := config.GetWritableImagesDir()
	if err != nil {
		t.Skipf("no writable images directory: %v", err)
	}

	for _, tc := range []struct{ name, title string }{{"hello/1.0", ""}, {"", "hello/1.0"}} {
		dest, err := registryPullDestination(tc.name, tc.title)
		if err != nil || dest != filepath.Join(images, "hello--1.0.sqf") {
			t.Errorf("destination of %+v = (%q, %v)", tc, dest, err)
		}
	}
	if _, err := registryPullDestination("", ""); err == nil {
		t.Error("a digest without a title guessed an install name")
	}
}

func TestPullPrefixPath(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{"text.sqf": "notes\n", "old.sqf": testenv.SquashFSHeader, "x.sqf": ""} {
		if name == "x.sqf" {
			if err := os.Mkdir(filepath.Join(dir, name), 0o755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for prefix, want := range map[string]string{
		"custom":     "custom.sqf",
		"custom.v1":  "custom.v1.sqf",
		"custom.sqf": "custom.sqf",
		"new/custom": "new/custom.sqf",
		"old.sqf":    "old.sqf",
		// Refused.
		".sqf":     "",
		"out/":     "",
		"out.img":  "",
		"out.sif":  "",
		"x.sqf":    "",
		"text.sqf": "",
		"text":     "",
		"..":       "",
		"a,b/out":  "",
		"a:b":      "",
	} {
		got, err := pullPrefixPath(dir + "/" + prefix)
		if want == "" {
			if err == nil {
				t.Errorf("--prefix %s = %q, want a refusal", prefix, got)
			}
			continue
		}
		if err != nil || got != filepath.Join(dir, want) {
			t.Errorf("--prefix %s = (%q, %v), want %s", prefix, got, err, want)
		}
	}
}

// A pull or resolve with nothing to look up, or with two builds named, is refused before the registry is asked.
func TestResolveRegistryArtifactNeedsOneBuild(t *testing.T) {
	cmd := newRegistryCommand()
	cmd.SetContext(t.Context())
	digest := "sha256:" + strings.Repeat("a", 64)
	for _, tc := range []struct{ spec, digest, want string }{
		{"", "", "give the name"},
		{"star/1@9f2c1ab", digest, "give the name alone, star/1"},
	} {
		opts := &registryOptions{repository: "registry.invalid/lab", digest: tc.digest}
		if _, _, err := resolveRegistryArtifact(cmd, opts, tc.spec); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q with --digest %q = %v, want %q", tc.spec, tc.digest, err, tc.want)
		}
	}
}
