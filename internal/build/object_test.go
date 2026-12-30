package build

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image/producer"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/testenv"
)

// writeRecipe creates a one-recipe collection and returns its root.
func writeRecipe(t *testing.T, nameVersion, content string) string {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "recipes", filepath.FromSlash(nameVersion))
	if err := os.MkdirAll(filepath.Dir(path), 0o775); err != nil {
		t.Fatalf("failed to create recipes dir: %v", err)
	}
	if err := os.WriteFile(path, []byte(testenv.Recipe(nameVersion, content)), 0o664); err != nil {
		t.Fatalf("failed to write recipe: %v", err)
	}
	return root
}

// setTestSource points the catalog at a single filesystem collection.
func setTestSource(t *testing.T, root string) {
	t.Helper()
	oldSources := config.Global.Sources
	config.Global.Sources = []catalog.Spec{{Name: "test", Base: root}}
	config.ResetCatalog()
	t.Cleanup(func() {
		config.Global.Sources = oldSources
		config.ResetCatalog()
	})
}

func TestParseScriptMetadata_RequiresTTY(t *testing.T) {
	// Create a temp script with an asked source
	tmp, err := os.CreateTemp("", "script-*.sh")
	if err != nil {
		t.Fatalf("failed to create temp file: %v", err)
	}
	defer os.Remove(tmp.Name())

	content := "#INPUT: crx arch=amd64,arm64 prompt='Paste the download link'\necho $CNT_BUILD_PREFIX\n"
	if _, err := tmp.WriteString(content); err != nil {
		t.Fatalf("failed to write to temp file: %v", err)
	}
	tmp.Close()

	base := &BuildObject{
		spec:        Spec{Image: ImageSpec{Name: "foo/bar"}},
		buildSource: tmp.Name(),
	}

	err = base.parseScriptMetadata(context.Background())
	if err == nil {
		t.Fatalf("expected error when interactive prompts are present but no TTY is available")
	}
}

func TestParseScriptMetadata_NoInteractive(t *testing.T) {
	// Create a temp script that asks nothing
	tmp, err := os.CreateTemp("", "script-*.sh")
	if err != nil {
		t.Fatalf("failed to create temp file: %v", err)
	}
	defer os.Remove(tmp.Name())

	content := "#DEP:foo/1.0\necho $CNT_BUILD_PREFIX\n"
	if _, err := tmp.WriteString(content); err != nil {
		t.Fatalf("failed to write to temp file: %v", err)
	}
	tmp.Close()

	base := &BuildObject{
		spec:        Spec{Image: ImageSpec{Name: "foo/bar"}},
		buildSource: tmp.Name(),
	}

	err = base.parseScriptMetadata(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(base.spec.Dependencies) == 0 {
		t.Fatalf("expected dependencies to be parsed")
	}
}

func TestParseScriptMetadata_NcpusFromSlurm(t *testing.T) {
	// Create a temp script with SLURM cpus-per-task directive
	tmp, err := os.CreateTemp("", "script-*.sh")
	if err != nil {
		t.Fatalf("failed to create temp file: %v", err)
	}
	defer os.Remove(tmp.Name())

	content := "#!/bin/bash\n#SBATCH --cpus-per-task=8\necho $CNT_BUILD_PREFIX\n"
	if _, err := tmp.WriteString(content); err != nil {
		t.Fatalf("failed to write to temp file: %v", err)
	}
	tmp.Close()

	base := &BuildObject{
		spec:        Spec{Image: ImageSpec{Name: "foo/bar"}},
		buildSource: tmp.Name(),
	}

	err = base.parseScriptMetadata(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if base.effectiveNcpus() != 8 {
		t.Fatalf("expected effectiveNcpus=8 from SLURM directive, got %d", base.effectiveNcpus())
	}
}

func TestParseScriptMetadata_NcpusFromPBS(t *testing.T) {
	// Create a temp script with PBS ncpus directive
	tmp, err := os.CreateTemp("", "script-*.sh")
	if err != nil {
		t.Fatalf("failed to create temp file: %v", err)
	}
	defer os.Remove(tmp.Name())

	content := "#!/bin/bash\n#PBS -l select=1:ncpus=16\necho $CNT_BUILD_PREFIX\n"
	if _, err := tmp.WriteString(content); err != nil {
		t.Fatalf("failed to write to temp file: %v", err)
	}
	tmp.Close()

	base := &BuildObject{
		spec:        Spec{Image: ImageSpec{Name: "foo/bar"}},
		buildSource: tmp.Name(),
	}

	err = base.parseScriptMetadata(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if base.effectiveNcpus() != 16 {
		t.Fatalf("expected effectiveNcpus=16 from PBS directive, got %d", base.effectiveNcpus())
	}
}

func TestNewBuildObject_DoesNotParseInteractiveWhenInstalled(t *testing.T) {
	imagesDir := t.TempDir()

	// Point the catalog at a collection providing a recipe with an asked source,
	// so parsing it would block on a prompt if it were attempted.
	setTestSource(t, writeRecipe(t, "cellranger/8.0.1",
		"#!/bin/bash\n#INPUT: crx arch=amd64,arm64 prompt='Paste the download link'\n"))

	// Create an overlay file in imagesDir to simulate already-installed overlay
	nameVersion := "cellranger/8.0.1"
	fileName := strings.ReplaceAll(module.Normalize(nameVersion), "/", "--") + ".sqf"
	overlayPath := filepath.Join(imagesDir, fileName)
	if err := os.WriteFile(overlayPath, []byte{}, 0o664); err != nil {
		t.Fatalf("failed to create overlay file: %v", err)
	}

	// Re-init data paths so the test's extra base dir is picked up
	config.InitDataPaths()

	// Call NewBuildObject: should return without attempting to parse the recipe inputs
	bo, err := NewBuildObject(context.Background(), nameVersion, false, imagesDir, false)
	if err != nil {
		t.Fatalf("NewBuildObject returned error: %v", err)
	}
	if bo == nil {
		t.Fatalf("expected non-nil BuildObject")
	}
}

// Planning a build changes nothing on disk. Starting it clears what an abandoned build left and writes the recipe.
func TestPlanningWritesAndRemovesNothing(t *testing.T) {
	imagesDir := t.TempDir()
	setTestSource(t, writeRecipe(t, "hello/1.0", "#!/bin/bash\necho hello\n"))

	target := filepath.Join(imagesDir, "hello--1.0.sqf")
	gone := BuildLockInfo{Runner: "local", Node: "cn009", PID: 31337}
	lockPath := target + ".lock"
	if err := producer.Acquire(lockPath, gone); err != nil {
		t.Fatal(err)
	}
	orphan := preparedPathFor(target, gone)
	if err := os.WriteFile(orphan, []byte("half an image"), 0o644); err != nil {
		t.Fatal(err)
	}

	obj, err := NewBuildObject(context.Background(), "hello/1.0", false, imagesDir, false)
	if err != nil {
		t.Fatalf("NewBuildObject: %v", err)
	}
	for _, path := range []string{lockPath, orphan} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("planning removed %s: %v", path, err)
		}
	}
	if _, err := os.Stat(obj.ws.Root); !os.IsNotExist(err) {
		t.Errorf("planning created the workspace %s", obj.ws.Root)
	}
	if path := obj.ScriptSpecs().ScriptPath; path != "" {
		t.Errorf("a job would name the script %s", path)
	}

	if _, err := obj.createBuildLock(context.Background()); err != nil {
		t.Fatalf("createBuildLock: %v", err)
	}
	defer obj.Cleanup(false) //nolint:errcheck
	defer obj.removeBuildLock()
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Error("the abandoned output survived the start of the build")
	}
	if _, err := os.Stat(obj.BuildSource()); err != nil {
		t.Errorf("the build has no recipe to run: %v", err)
	}
}

func TestNewBuildObject_ErrorsWhenBuildLockExists(t *testing.T) {
	imagesDir := t.TempDir()

	// Point the catalog at a collection providing a recipe with an asked source,
	// so parsing it would block on a prompt if it were attempted.
	setTestSource(t, writeRecipe(t, "cellranger/8.0.1",
		"#!/bin/bash\n#INPUT: crx arch=amd64,arm64 prompt='Paste the download link'\n"))

	// Simulate a build in progress: claim and hold the lock next to the target
	// image, as a running build does, so isBuildLockStale() treats it as active.
	nameVersion := "cellranger/8.0.1"
	sqfName := strings.ReplaceAll(module.Normalize(nameVersion), "/", "--") + ".sqf"
	lockPath := filepath.Join(imagesDir, sqfName+".lock")
	liveLock := BuildLockInfo{
		Runner:    "local",
		Node:      hostname(),
		PID:       os.Getpid(),
		CreatedAt: time.Now().Format(time.RFC3339),
	}
	hold, err := acquireBuildLockFile(lockPath, liveLock)
	if err != nil {
		t.Fatalf("failed to create lock file: %v", err)
	}
	defer os.Remove(lockPath)
	defer hold.Close() //nolint:errcheck

	// Re-init data paths so the test's extra base dir is picked up
	config.InitDataPaths()

	// Call NewBuildObject: should return an error with lock details.
	_, err = NewBuildObject(context.Background(), nameVersion, false, imagesDir, false)
	if err == nil {
		t.Fatal("expected error when build lock file exists, got nil")
	}
	if !strings.Contains(err.Error(), "build lock found") {
		t.Fatalf("unexpected error message: %v", err)
	}
}

// An external build's name decides its /cnt/<name> prefix and, through
// key.Role, which dependencies count toward its equivalence. #TARGET: is where
// that name comes from; -p only says where the file goes.
func TestExternalSourceTakesItsNameFromTarget(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "build.sh")
	if err := os.WriteFile(src, []byte(
		"#!/usr/bin/env bash\n#TYPE: data\n#TARGET: star/2.7.11b/index\necho $CNT_BUILD_PREFIX\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	b, err := FromExternalSource(t.Context(), filepath.Join(dir, "idx"), src, false, dir, false)
	if err != nil {
		t.Fatalf("FromExternalSource: %v", err)
	}
	if got := b.spec.Image.Name; got != "star/2.7.11b/index" {
		t.Errorf("name = %q, want the declared #TARGET:", got)
	}
	if got := b.spec.Image.Prefix; got != "/cnt/star/2.7.11b/index" {
		t.Errorf("prefix = %q, want it derived from #TARGET:", got)
	}
	// The file keeps the -p name: the two namespaces are deliberately unrelated.
	if want := filepath.Join(dir, "idx.sqf"); b.tgt.Path != want {
		t.Errorf("target = %q, want %q", b.tgt.Path, want)
	}
}

// The manifest records the #ENV: values the runtime document exports, which is where verification takes them from.
func TestExternalSourceRecordsItsEnv(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "build.sh")
	if err := os.WriteFile(src, []byte("#ENV: TOOL_HOME value={prefix}/share\necho $CNT_BUILD_PREFIX\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := FromExternalSource(t.Context(), filepath.Join(dir, "tool"), src, false, dir, false)
	if err != nil {
		t.Fatalf("FromExternalSource: %v", err)
	}
	want := []meta.EnvVar{{Key: "TOOL_HOME", Value: "{prefix}/share"}}
	if got := b.Manifest().Source.Env; !slices.Equal(got, want) || !slices.Equal(got, b.Runtime().Env) {
		t.Errorf("manifest env = %v, runtime env = %v", got, b.Runtime().Env)
	}
}

// A script that asks is recorded as asking, so a rebuild from its manifest puts the question again.
func TestExternalSourceRecordsThatItAsks(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "build.sh")
	if err := os.WriteFile(src, []byte(
		"#!/usr/bin/env bash\n#TARGET: tool/1.0\n#INPUT: rel arch=amd64,arm64 prompt='paste a link'\necho $CNT_BUILD_PREFIX\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	b, err := FromExternalSource(PlanOnly(t.Context()), filepath.Join(dir, "tool"), src, false, dir, false)
	if err != nil {
		t.Fatalf("FromExternalSource: %v", err)
	}
	if !b.spec.Source.RequiresInput {
		t.Error("the spec does not record that the script asks")
	}
}

// A definition names itself with #TARGET: the way a shell script does.
func TestExternalDefinitionTakesItsNameFromTarget(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "tool.def")
	if err := os.WriteFile(src, []byte(
		"#TARGET: ubuntu24/tool\nBootstrap: docker\nFrom: ubuntu:24.04\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	b, err := FromExternalSource(t.Context(), filepath.Join(dir, "idx"), src, true, dir, false)
	if err != nil {
		t.Fatalf("FromExternalSource: %v", err)
	}
	if got := b.spec.Image.Name; got != "ubuntu24/tool" {
		t.Errorf("name = %q, want the declared #TARGET:", got)
	}
}

// WithName decides the name and leaves the file where the path put it, over both
// a #TARGET: and the basename.
func TestWithNameOverridesTheNameNotTheFile(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "build.sh")
	if err := os.WriteFile(src, []byte(
		"#!/usr/bin/env bash\n#TARGET: declared/1.0\necho $CNT_BUILD_PREFIX\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	b, err := FromExternalSource(t.Context(), filepath.Join(dir, "a--b"), src, false, dir, false, WithName("star=2.7"))
	if err != nil {
		t.Fatalf("FromExternalSource: %v", err)
	}
	if got := b.spec.Image.Name; got != "star/2.7" {
		t.Errorf("external name = %q, want the WithName value normalized", got)
	}
	if want := filepath.Join(dir, "a--b.sqf"); b.tgt.Path != want {
		t.Errorf("external target = %q, want %q", b.tgt.Path, want)
	}

	c, err := NewCondaObjectWithSource("plain@1", "", dir, false, WithName("star/2.7"))
	if err != nil {
		t.Fatalf("NewCondaObjectWithSource: %v", err)
	}
	if got := c.spec.Image.Name; got != "star/2.7" {
		t.Errorf("conda name = %q, want star/2.7", got)
	}
	if want := filepath.Join(dir, "plain@1.sqf"); c.tgt.Path != want {
		t.Errorf("conda target = %q, want %q", c.tgt.Path, want)
	}
}

// Without #TARGET: the name is the -p basename, which is the historical
// behaviour and stays.
func TestExternalSourceFallsBackToThePrefixBasename(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "build.sh")
	if err := os.WriteFile(src, []byte("#!/usr/bin/env bash\necho $CNT_BUILD_PREFIX\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	b, err := FromExternalSource(t.Context(), filepath.Join(dir, "demo"), src, false, dir, false)
	if err != nil {
		t.Fatalf("FromExternalSource: %v", err)
	}
	if got := b.spec.Image.Name; got != "demo" {
		t.Errorf("name = %q, want the -p basename", got)
	}
}

// Declaring a dependency without naming yourself leaves the dependency's role —
// and so the artifact's equivalence — decided by where the file was written.
func TestExternalSourceRefusesDependenciesWithoutTarget(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "build.sh")
	if err := os.WriteFile(src, []byte(
		"#!/usr/bin/env bash\n#TYPE: data\n#DEP: samtools/1.21\necho hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := FromExternalSource(t.Context(), filepath.Join(dir, "idx"), src, false, dir, false)
	if err == nil {
		t.Fatal("a #DEP: without #TARGET: was accepted")
	}
	if !strings.Contains(err.Error(), "#TARGET:") {
		t.Errorf("refusal does not name the remedy: %v", err)
	}
}

// The data-only rule is not a catalog-recipe rule: an external build reaches it
// too, whatever it is named and wherever -p puts it.
func TestExternalSourceRefusesDependenciesOnAnApp(t *testing.T) {
	for _, tc := range []struct{ name, content string }{
		{"WithTarget", "#!/usr/bin/env bash\n#TYPE: app\n#TARGET: mytool/1.0\n#DEP: samtools/1.21\n"},
		{"WithoutTarget", "#!/usr/bin/env bash\n#TYPE: app\n#DEP: samtools/1.21\n"},
		{"TypeOmittedDefaultsToApp", "#!/usr/bin/env bash\n#TARGET: mytool/1.0\n#DEP: samtools/1.21\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			src := filepath.Join(dir, "build.sh")
			if err := os.WriteFile(src, []byte(tc.content), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := FromExternalSource(t.Context(), filepath.Join(dir, "idx"), src, false, dir, false)
			if err == nil {
				t.Fatal("an app declaring #DEP: was accepted")
			}
			if !strings.Contains(err.Error(), "only data has build dependencies") {
				t.Errorf("refusal does not name the rule: %v", err)
			}
		})
	}
}

// A path names neither an artifact nor an identity, so nothing could re-resolve
// it elsewhere or regenerate a key from it.
func TestExternalSourceRefusesAPathDependency(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "build.sh")
	if err := os.WriteFile(src, []byte(
		"#!/usr/bin/env bash\n#TYPE: data\n#TARGET: grch38/index\n#DEP: overlays/tool.sqf\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := FromExternalSource(t.Context(), filepath.Join(dir, "idx"), src, false, dir, false)
	if err == nil {
		t.Fatal("a path #DEP: was accepted")
	}
	if !strings.Contains(err.Error(), "not an overlay path") {
		t.Errorf("refusal does not name the rule: %v", err)
	}
}

// A build reads the resource headers like a run script does. A container header is
// a run script's, and a build recipe refuses it.
func TestParseScriptMetadata_ResourceHeaders(t *testing.T) {
	path := filepath.Join(t.TempDir(), "recipe.sh")
	text := "#!/bin/bash\n#NCPU: 8\n#MEM: 16G\n#TIME: 3h\necho $CNT_BUILD_PREFIX\n"
	if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	b := &BuildObject{spec: Spec{Image: ImageSpec{Name: "foo/bar"}}, buildSource: path}
	if err := b.parseScriptMetadata(context.Background()); err != nil || b.effectiveNcpus() != 8 {
		t.Fatalf("ncpus=%d err=%v, want 8 and no error", b.effectiveNcpus(), err)
	}

	if err := os.WriteFile(path, []byte("#!/bin/bash\n#NCPU: 8\n#BIND: /a:/b\necho $CNT_BUILD_PREFIX\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	b = &BuildObject{spec: Spec{Image: ImageSpec{Name: "foo/bar"}}, buildSource: path}
	if err := b.parseScriptMetadata(context.Background()); err == nil || !strings.Contains(err.Error(), "3: #BIND") {
		t.Errorf("err = %v, want #BIND refused", err)
	}
}

// A description comes from the file's own #DESC:, and WithDescription replaces
// it. A package list has no file to read one from.
func TestDescriptionOfASourceBuild(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	yml := write("env.yml", "#DESC: RNA-seq tools\nname: rnaseq\ndependencies:\n  - salmon\n")
	bare := write("bare.yml", "name: bare\ndependencies:\n  - salmon\n")
	sh := write("tool.sh", "#!/usr/bin/env bash\n#DESC: From the script\necho $CNT_BUILD_PREFIX\n")

	cases := []struct {
		name  string
		build func(opts ...Option) (*BuildObject, error)
		opts  []Option
		want  string
	}{
		{"yml reads its #DESC:", func(o ...Option) (*BuildObject, error) {
			return NewCondaObjectWithSource("rnaseq", yml, dir, false, o...)
		}, nil, "RNA-seq tools"},
		{"yml without #DESC:", func(o ...Option) (*BuildObject, error) {
			return NewCondaObjectWithSource("bare", bare, dir, false, o...)
		}, nil, ""},
		{"option replaces #DESC: in a yml", func(o ...Option) (*BuildObject, error) {
			return NewCondaObjectWithSource("rnaseq", yml, dir, false, o...)
		}, []Option{WithDescription("Mine")}, "Mine"},
		{"option describes a package list", func(o ...Option) (*BuildObject, error) {
			return NewCondaObjectWithPackages("nvim", []string{"nvim", "nodejs"}, dir, false, o...)
		}, []Option{WithDescription("Editor")}, "Editor"},
		{"option replaces #DESC: in a script", func(o ...Option) (*BuildObject, error) {
			return FromExternalSource(t.Context(), filepath.Join(dir, "tool"), sh, false, dir, false, o...)
		}, []Option{WithDescription("Mine")}, "Mine"},
		{"script keeps its #DESC:", func(o ...Option) (*BuildObject, error) {
			return FromExternalSource(t.Context(), filepath.Join(dir, "tool"), sh, false, dir, false, o...)
		}, nil, "From the script"},
	}
	for _, tc := range cases {
		b, err := tc.build(tc.opts...)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := b.spec.Image.Description; got != tc.want {
			t.Errorf("%s: description = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A name of several parts is one file, whether or not it is also given as the artifact's name.
func TestCondaFileOfANameWithParts(t *testing.T) {
	dir := t.TempDir()
	for _, opts := range [][]Option{nil, {WithName("demo/range")}} {
		b, err := NewCondaObjectWithPackages("demo/range", []string{"zlib"}, dir, false, opts...)
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Join(dir, "demo--range.sqf"); b.tgt.Path != want || b.NameVersion() != "demo/range" {
			t.Errorf("with %d options: %s at %s, want demo/range at %s", len(opts), b.NameVersion(), b.tgt.Path, want)
		}
	}
}

// A described build takes the user's description, and its scheduler job repeats
// it.
func TestSetDescription(t *testing.T) {
	b, err := NewCondaObjectWithPackages("nvim", []string{"nvim", "nodejs"}, t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(b.jobTarget(), " "); got != "nvim" {
		t.Errorf("job target without a description = %q, want the name alone", got)
	}
	b.SetDescription("Editor")
	if got := b.spec.Image.Description; got != "Editor" {
		t.Errorf("description = %q, want Editor", got)
	}
	if got := strings.Join(b.jobTarget(), " "); got != "nvim --desc Editor" {
		t.Errorf("job target = %q, want the name and --desc", got)
	}
}

// A name of more than two parts is no conda package, so what is missing is its recipe.
func TestCondaFieldsReportAMissingRecipe(t *testing.T) {
	for name, noRecipe := range map[string]bool{
		"grch38/genome/gencode": true,
		"ubuntu24/r/4.6.1":      true,
		"samtools":              false,
	} {
		b := &BuildObject{spec: Spec{Image: ImageSpec{Name: name}}}
		err := b.setupCondaFields()
		if err == nil || errors.Is(err, ErrNoRecipe) != noRecipe {
			t.Errorf("%s: err = %v, want ErrNoRecipe %v", name, err, noRecipe)
		}
	}
}

// A file's #DEP: are planned into the images directory, and a source's recipe of its name adds nothing.
func TestAFileBuildPlansItsOwnDependencies(t *testing.T) {
	root := writeRecipe(t, "demo/needs/x", "#DEP: demo/other/b\n")
	for name, content := range map[string]string{
		"demo/dep/a":    "",
		"demo/other/b":  "",
		"demo/dep/loop": "#DEP: demo/needs/x\n",
	} {
		path := filepath.Join(root, "recipes", filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o775); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(testenv.Recipe(name, content)), 0o664); err != nil {
			t.Fatal(err)
		}
	}
	setTestSource(t, root)

	plan := func(t *testing.T, dep, images, out string) (*BuildGraph, error) {
		t.Helper()
		script := filepath.Join(t.TempDir(), "x.sh")
		text := "#!/usr/bin/env bash\n#TYPE: data\n#TARGET: demo/needs/x\n#DEP: " + dep + "\necho x > \"$CNT_BUILD_PREFIX/x\"\n"
		if err := os.WriteFile(script, []byte(text), 0o664); err != nil {
			t.Fatal(err)
		}
		obj, err := FromExternalSource(PlanOnly(t.Context()), filepath.Join(out, "x"), script, false, out, false)
		if err != nil {
			t.Fatalf("FromExternalSource: %v", err)
		}
		return NewBuildGraph(PlanOnly(t.Context()), []*BuildObject{obj}, images, false, false)
	}
	steps := func(g *BuildGraph) []string {
		var out []string
		for _, step := range g.Plan() {
			out = append(out, step.Name+" in "+filepath.Dir(step.Path))
		}
		return out
	}

	images, out := t.TempDir(), t.TempDir()
	graph, err := plan(t, "demo/dep/a", images, out)
	if err != nil {
		t.Fatalf("NewBuildGraph: %v", err)
	}
	if got, want := steps(graph), []string{"demo/dep/a in " + images, "demo/needs/x in " + out}; !slices.Equal(got, want) {
		t.Errorf("plan = %v, want %v", got, want)
	}

	if _, err := plan(t, "demo/dep/loop", images, out); err == nil || !strings.Contains(err.Error(), "dependency cycle") {
		t.Errorf("a dependency leading back to the file: err = %v, want a cycle", err)
	}

	if err := os.WriteFile(filepath.Join(out, "x.sqf"), []byte("x"), 0o664); err != nil {
		t.Fatal(err)
	}
	graph, err = plan(t, "demo/dep/a", images, out)
	if err != nil {
		t.Fatalf("NewBuildGraph: %v", err)
	}
	if got, want := steps(graph), []string{"demo/needs/x in " + out}; !slices.Equal(got, want) {
		t.Errorf("plan with the output there = %v, want %v", got, want)
	}
}
