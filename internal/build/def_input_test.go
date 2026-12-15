package build

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/utils"
)

// Every stage with a %post gets the files and the export lines. The rest of the definition stays as written.
func TestAddToDefinition(t *testing.T) {
	def := "Bootstrap: docker\nFrom: a:1\n%post\n  make\n\nBootstrap: docker\nFrom: b:1\n%files from one\n  /x /x\n\n" +
		"Bootstrap: docker\nFrom: c:1\n%post -c /bin/bash\n  apt-get -y install \"$CNT_BUILD_INPUT_deb\""
	got := string(addToDefinition([]byte(def), []string{`"/host/a.deb" /cnt_input/deb/a.deb`}, []string{"CNT_BUILD_INPUT_deb=/cnt_input/deb/a.deb"}))

	const export = "export CNT_BUILD_INPUT_deb=/cnt_input/deb/a.deb\n"
	const files = "\n%files\n    \"/host/a.deb\" /cnt_input/deb/a.deb\n"
	want := "Bootstrap: docker\nFrom: a:1\n%post\n" + export + "  make\n\n" + files +
		"Bootstrap: docker\nFrom: b:1\n%files from one\n  /x /x\n\n" +
		"Bootstrap: docker\nFrom: c:1\n%post -c /bin/bash\n" + export + "  apt-get -y install \"$CNT_BUILD_INPUT_deb\"" + files
	if got != want {
		t.Errorf("definition =\n%s\nwant\n%s", got, want)
	}
}

// An export line would break another interpreter, and a definition with no %post gets nothing.
func TestAddToDefinitionLeavesWhatCannotTakeLines(t *testing.T) {
	const head = "Bootstrap: docker\nFrom: a:1\n"
	for _, def := range []string{head, head + "%runscript\n  true\n", head + "%post -c /usr/bin/python3\nprint(1)\n"} {
		if got := string(addToDefinition([]byte(def), nil, []string{"NCPU=2"})); got != def {
			t.Errorf("definition %q became %q", def, got)
		}
	}
	// Its files are still copied in: it reads them by path.
	got := string(addToDefinition([]byte(head+"%post -c /usr/bin/python3\nprint(1)\n"), []string{"a b"}, []string{"NCPU=2"}))
	if !strings.Contains(got, "%files\n    a b\n") || strings.Contains(got, "export") {
		t.Errorf("definition = %q", got)
	}
}

// A definition's resources are read from a source and from a file, and reach its %post.
func TestDefinitionReadsItsResources(t *testing.T) {
	const def = "#TARGET: ubuntu24/tool\n#NCPU: 3\nBootstrap: docker\nFrom: ubuntu:24.04\n%post\n  make -j\"$NCPU\"\n"

	check := func(t *testing.T, obj *BuildObject, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if got := obj.effectiveNcpus(); got != 3 {
			t.Errorf("effectiveNcpus = %d, want 3", got)
		}
		if err := ensureWorkspaceRoot(obj); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { obj.Cleanup(false) }) //nolint:errcheck
		path, err := obj.writeBuildDef([]byte(def))
		if err != nil || path == "" {
			t.Fatalf("writeBuildDef = %q, %v", path, err)
		}
		got := readFile(t, path)
		if !strings.Contains(got, "%post\nexport NNODE=1\n") || !strings.Contains(got, "export NCPU=3\n") {
			t.Errorf("definition = %q", got)
		}
		script := "/.singularity.d/env/91-cnt-" + strings.ReplaceAll(obj.NameVersion(), "/", "--") + ".sh"
		if !strings.Contains(got, "export CNT_BUILD_ACTIVATE_SCRIPT='"+script+"'\n") {
			t.Errorf("definition = %q, want the activate script %s", got, script)
		}
	}
	t.Run("from a source", func(t *testing.T) {
		setTestSource(t, writeRecipe(t, "ubuntu24/tool.def", def))
		obj, err := NewBuildObject(context.Background(), "ubuntu24/tool", false, t.TempDir(), false)
		check(t, obj, err)
	})
	t.Run("from a file", func(t *testing.T) {
		source := filepath.Join(t.TempDir(), "tool.def")
		if err := os.WriteFile(source, []byte(def), 0o644); err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		obj, err := FromExternalSource(context.Background(), filepath.Join(dir, "tool"), source, true, dir, false)
		check(t, obj, err)
	})
}

// The inputs leave the sandbox, and a link where Apptainer's copy of the definition was is replaced, not written through.
func TestRemoveAdded(t *testing.T) {
	sandbox := t.TempDir()
	kept := filepath.Join(t.TempDir(), "outside")
	input := filepath.Join(sandbox, "cnt_input", "deb")
	for _, dir := range []string{input, filepath.Join(sandbox, ".singularity.d")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	copied := filepath.Join(sandbox, ".singularity.d", "Singularity")
	for path, text := range map[string]string{kept: "untouched", filepath.Join(input, "a.deb"): "bytes"} {
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(kept, copied); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(input, 0o555); err != nil {
		t.Fatal(err)
	}

	if err := removeAdded(sandbox, []byte("Bootstrap: scratch\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(sandbox, "cnt_input")); !os.IsNotExist(err) {
		t.Errorf("cnt_input is still there: %v", err)
	}
	if got := readFile(t, copied); got != "Bootstrap: scratch\n" {
		t.Errorf("recorded definition = %q", got)
	}
	if got := readFile(t, kept); got != "untouched" {
		t.Errorf("the link was written through: %q", got)
	}
}

const promptDef = "#TARGET: ubuntu24/tool\n#INPUT: deb arch=noarch prompt='Paste the link'\nBootstrap: docker\nFrom: ubuntu:24.04\n%post\n  true\n"

// A definition asks its questions whether it comes from a source or from a file, and --yes answers none of them.
// An input named with --input is not asked.
func TestDefinitionAsksForItsInputs(t *testing.T) {
	old := utils.YesMode
	utils.YesMode = true
	t.Cleanup(func() { utils.YesMode = old })

	file := filepath.Join(t.TempDir(), "deb.tar.gz")
	if err := os.WriteFile(file, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	named := WithInputOverrides(context.Background(), []InputOverride{{Name: "deb", Value: file}})

	cases := []struct {
		name string
		make func(t *testing.T, ctx context.Context) (*BuildObject, error)
	}{
		{"from a source", func(t *testing.T, ctx context.Context) (*BuildObject, error) {
			setTestSource(t, writeRecipe(t, "ubuntu24/tool.def", promptDef))
			return NewBuildObject(ctx, "ubuntu24/tool", false, t.TempDir(), false)
		}},
		{"from a file", func(t *testing.T, ctx context.Context) (*BuildObject, error) {
			source := filepath.Join(t.TempDir(), "tool.def")
			if err := os.WriteFile(source, []byte(promptDef), 0o644); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			return FromExternalSource(ctx, filepath.Join(dir, "tool"), source, true, dir, false)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.make(t, context.Background()); err == nil || !strings.Contains(err.Error(), "--yes") {
				t.Errorf("error = %v, want --yes refused for the question", err)
			}
			obj, err := tc.make(t, named)
			if err != nil {
				t.Fatal(err)
			}
			if len(obj.InputAnswers()) != 0 || !obj.Spec().Source.RequiresInput {
				t.Errorf("answers = %q, requires input = %v; want none asked, and the recipe still asks", obj.InputAnswers(), obj.Spec().Source.RequiresInput)
			}
		})
	}
}

// onlyReadsAsDefinition is refused as a script and would be noarch without its #PH: line, so a caller that reads it right names it a definition.
const onlyReadsAsDefinition = "#TARGET: u/a/{{v}}\n#PH: v arch=amd64 values=1\n#INPUT: deb arch=noarch url=https://example.invalid/a.deb\n" +
	"Bootstrap: docker\nFrom: ubuntu:24.04\n%post\n  true\n"

func TestEmbeddedDefinitionKeepsItsInputs(t *testing.T) {
	manifest := meta.Manifest{Name: "u/a/1", BuildType: meta.BuildTypeDef, Source: meta.Source{Placeholders: map[string]string{"v": "1"}}}
	_, runnable, err := readLockedRecipe(manifest, map[string][]byte{meta.RecipeFileName: []byte(onlyReadsAsDefinition)})
	if err != nil || runnable.Noarch() {
		t.Fatalf("readLockedRecipe: noarch = %v, %v", runnable != nil && runnable.Noarch(), err)
	}

	b := &BuildObject{spec: Spec{Source: SourceSpec{
		Definition:   &DefinitionSource{File: SourceFile{Name: meta.RecipeFileName, Data: []byte(onlyReadsAsDefinition)}},
		Placeholders: map[string]string{"v": "1"},
	}}}
	b.embedSource(b.spec.Source.Definition.File)
	inputs, err := b.declaredInputs()
	if err != nil || len(inputs) != 1 || inputs[0].Name != "deb" {
		t.Errorf("declaredInputs = %+v, %v", inputs, err)
	}
}
