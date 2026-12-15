package build

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/libexec"
)

// isolatedScriptBuild is a script build whose workspace lives under a temp dir.
func isolatedScriptBuild(t *testing.T) (*BuildObject, string) {
	t.Helper()
	root := t.TempDir()
	recipe := filepath.Join(t.TempDir(), "recipe.sh")
	if err := os.WriteFile(recipe, []byte("#!/bin/bash\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	b := &BuildObject{
		spec:        Spec{Image: ImageSpec{Name: "tool/1.0", Type: artifact.TypeApp}},
		buildType:   BuildTypeScript,
		buildSource: recipe,
		ws: Workspace{
			Root:   root,
			CntDir: filepath.Join(root, "work", "cnt"),
			TmpDir: filepath.Join(root, "work", "tmp"),
		},
	}
	return b, recipe
}

func TestScriptBuildIsIsolated(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	b, recipe := isolatedScriptBuild(t)

	opts, _, err := b.buildExecOpts()
	if err != nil {
		t.Fatal(err)
	}
	if !opts.Isolated || opts.Workdir != filepath.Join(b.ws.Root, "contain") {
		t.Errorf("Isolated = %v, Workdir = %q, want an isolated launch backed by the workspace", opts.Isolated, opts.Workdir)
	}
	if info, err := os.Stat(opts.Workdir); err != nil || !info.IsDir() {
		t.Errorf("work directory %s was not created: %v", opts.Workdir, err)
	}

	if i := slices.Index(opts.ApptainerFlags, "--pwd"); i < 0 || opts.ApptainerFlags[i+1] != ScratchPath {
		t.Errorf("ApptainerFlags = %v, want the recipe to start in %s", opts.ApptainerFlags, ScratchPath)
	}

	// /tmp and $TMPDIR are one directory.
	for _, dest := range []string{ScratchPath, "/tmp"} {
		if want := b.ws.TmpDir + ":" + dest; !slices.Contains(opts.BindPaths, want) {
			t.Errorf("BindPaths = %v, want %q", opts.BindPaths, want)
		}
	}

	inContainer := RecipePath + "/recipe.sh"
	if want := recipe + ":" + inContainer + ":ro"; !slices.Contains(opts.BindPaths, want) {
		t.Errorf("BindPaths = %v, want the recipe %q", opts.BindPaths, want)
	}
	if script := strings.Join(opts.Command, " "); !strings.Contains(script, "pipefail "+inContainer) {
		t.Errorf("the script should run the recipe at %s: %s", inContainer, script)
	}
	for _, bind := range opts.BindPaths {
		if src, _, _ := strings.Cut(bind, ":"); src == cwd {
			t.Errorf("the current directory is bound: %s", bind)
		}
	}
}

func TestDefBuildTmpIsStickyAndWorldWritable(t *testing.T) {
	b, _ := isolatedScriptBuild(t)
	dir, err := b.emptyTmpDir()
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode(); got&os.ModeSticky == 0 || got.Perm() != 0o777 {
		t.Errorf("mode = %v, want a sticky directory writable by everyone", got)
	}
}

// Only the micromamba binary reaches a build, at a fixed path and read-only. The rest of the toolchain runs on the host.
func TestScriptBuildBindsOnlyMicromamba(t *testing.T) {
	withProvisionedLibexec(t)
	host, ok := libexec.MicromambaPath()
	if !ok {
		t.Fatal("the stub toolchain has no micromamba")
	}
	b, _ := isolatedScriptBuild(t)

	opts, _, err := b.buildExecOpts()
	if err != nil {
		t.Fatal(err)
	}
	if want := host + ":" + MicromambaBin + ":ro"; !slices.Contains(opts.BindPaths, want) {
		t.Errorf("BindPaths = %v, want %q", opts.BindPaths, want)
	}
	dir, _ := libexec.Dir()
	for _, bind := range opts.BindPaths {
		if src, _, _ := strings.Cut(bind, ":"); src == dir {
			t.Errorf("the whole toolchain is bound: %s", bind)
		}
	}
	if script := strings.Join(opts.Command, " "); !strings.Contains(script, `export PATH="$PATH":'`+MicromambaDir+`'`) {
		t.Errorf("PATH should gain %s: %s", MicromambaDir, script)
	}
}
