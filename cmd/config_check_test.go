package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/settings"
	"github.com/condatainer/condatainer/internal/settings/settingstest"
)

func writeLayer(t *testing.T, name, typ, content string) *config.Layer {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	l, err := config.ReadLayer(path, typ)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func findingTexts(fs []configFinding) string {
	var b strings.Builder
	for _, f := range fs {
		fmt.Fprintf(&b, "%s %s\n", filepath.Base(f.Where), f.Message)
	}
	return b.String()
}

func TestCheckReportsUnknownBadAndUnrunnable(t *testing.T) {
	l := writeLayer(t, "config.yaml", "user", `build:
  ncpu: 0
  ncpus: 4
  mem: 8g
autoload_gpu: maybe
host_apptainer: /nonexistent/apptainer
sources:
  - lab: /x
`)
	got := findingTexts(checkLayerFile(l))
	for _, want := range []string{
		`config.yaml:3 unknown key "build.ncpus"`,
		"config.yaml:2 build.ncpu: 0 is below the minimum 1",
		"config.yaml:5 autoload_gpu:",
		"config.yaml:6 host_apptainer /nonexistent/apptainer:",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "mem") || strings.Contains(got, "sources") {
		t.Errorf("a good key or sources was reported:\n%s", got)
	}
}

// What a file holds and no command reads is a problem.
func TestCheckReportsWhatIsNeverRead(t *testing.T) {
	l := writeLayer(t, "config.yaml", "user", `build:
  ncpu: 2
  NCPU: 3
bind: [/a]
channels: 5
build:
  mem: 8g
build.time: 1h
bind: [/b]
build.ncpu: 4
sources:
  - lab: /x
  - site /y
  - a: /a
    b: /b
`)
	got := findingTexts(checkLayerFile(l))
	want := `config.yaml:2 build.ncpu is already set on line 10, so this one is ignored
config.yaml:3 build.ncpu is already set on line 2, so this one is ignored
config.yaml:6 build is already set on line 1, so this one is ignored
config.yaml:9 bind is already set on line 4, so this one is ignored
config.yaml:13 a source is not written as ` + "`- name: path or URL`" + `
config.yaml:14 a source is not written as ` + "`- name: path or URL`" + `
config.yaml:5 channels holds a single value, not a list
`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if got := findingTexts(checkLayerFile(writeLayer(t, "config.yaml", "user", "sources: {lab: /x}\n"))); !strings.Contains(got, "sources is not a list") {
		t.Errorf("sources as a mapping: %q", got)
	}
}

func TestCheckReportsAValueAHigherLayerOverrides(t *testing.T) {
	user := writeLayer(t, "user.yaml", "user", "build:\n  ncpu: 8\n")
	site := writeLayer(t, "site.yaml", "cnt-root", "build:\n  ncpu: 4\n")
	settings.SetLayers([]settings.Layer{user, site})
	t.Cleanup(func() { settings.SetLayers(nil) })

	var info []string
	for _, f := range checkConfig([]*config.Layer{user, site}, nil) {
		if f.Problem {
			t.Errorf("problem: %+v", f)
		} else {
			info = append(info, f.Message)
		}
	}
	if len(info) != 1 || info[0] != "build.ncpu in cnt-root is overridden by user" {
		t.Errorf("info = %v", info)
	}
}

// A scheduler.bin that is not here is shown and does not fail the check. One that is no submit command is a problem.
func TestCheckReportsSchedulerBin(t *testing.T) {
	for text, problem := range map[string]bool{"/nonexistent/sbatch": false, "/usr/bin/ls": true} {
		got := checkLayerFile(writeLayer(t, "config.yaml", "user", "scheduler:\n  bin: "+text+"\n"))
		if len(got) == 0 || got[0].Problem != problem || got[0].Warning == problem || !strings.Contains(got[0].Message, text) {
			t.Errorf("%s: findings = %+v", text, got)
		}
	}
}

func TestCheckReportsUnknownConfigVariables(t *testing.T) {
	got := checkEnvironment([]string{"CNT_CONFIG_BUILD_NCPU=4", "CNT_CONFIG_BUILD_NCPUS=4", "CNT_ROOT=/x", "HOME=/h"})
	if len(got) != 1 || got[0].Where != "CNT_CONFIG_BUILD_NCPUS" || !got[0].Problem {
		t.Errorf("findings = %+v", got)
	}
}

func TestConfigHelpFindsKeysAndSections(t *testing.T) {
	if _, ok := settings.Lookup("scheduler.slurm.emit_mem"); !ok {
		t.Fatal("key is not registered")
	}
	if got := settings.Section("scheduler.slurm"); len(got) != 1 {
		t.Errorf("section = %d keys", len(got))
	}
	if flags := (func() []string { k, _ := settings.Lookup("build.compress_args"); return k.FlagNames() })(); len(flags) < 2 {
		t.Errorf("compress_args flags = %v", flags)
	}
}

// declareRenamed registers a key with an old name and a removed one for one test.
func declareRenamed(t *testing.T) {
	settingstest.Declare(t, func() {
		settings.Bool("test.renamed.new", settings.Help("renamed"),
			settings.Renamed("test.renamed.old", settings.DeprecatedIn("0.5")))
		settings.Retired("test.renamed.gone", "set test.renamed.new instead", settings.RetiredIn("0.5"))
	})
}

func TestCheckReportsRenamedAndRemovedKeys(t *testing.T) {
	declareRenamed(t)
	l := writeLayer(t, "config.yaml", "user", "test:\n  renamed:\n    old: true\n    gone: 1\n")
	findings := checkLayerFile(l)
	if len(findings) != 2 {
		t.Fatalf("findings = %+v", findings)
	}
	old, gone := findings[0], findings[1]
	if old.Problem || !old.Deprecated || old.Rename == nil ||
		!strings.Contains(old.Message, "test.renamed.old is deprecated since 0.5; use test.renamed.new") {
		t.Errorf("renamed = %+v", old)
	}
	if !gone.Problem || !strings.Contains(gone.Message, "was removed since 0.5: set test.renamed.new instead") {
		t.Errorf("removed = %+v", gone)
	}
}

func TestCheckReportsRenamedAndRemovedVariables(t *testing.T) {
	declareRenamed(t)
	got := checkEnvironment([]string{"CNT_CONFIG_TEST_RENAMED_OLD=1", "CNT_CONFIG_TEST_RENAMED_GONE=1"})
	if len(got) != 2 || !got[1].Deprecated && !got[0].Deprecated {
		t.Fatalf("findings = %+v", got)
	}
	var dep, problem configFinding
	for _, f := range got {
		if f.Deprecated {
			dep = f
		} else {
			problem = f
		}
	}
	if !strings.Contains(dep.Message, "use CNT_CONFIG_TEST_RENAMED_NEW") || !problem.Problem {
		t.Errorf("dep = %+v, problem = %+v", dep, problem)
	}
}

func TestFixRenamesRewritesTheKeyAndKeepsComments(t *testing.T) {
	declareRenamed(t)
	l := writeLayer(t, "config.yaml", "user", "# mine\ntest:\n  renamed:\n    old: true # keep\nautoload_gpu: false\n")
	findings := fixRenames(checkLayerFile(l), fixOptions{})
	if len(findings) != 1 || findings[0].Deprecated || !strings.HasPrefix(findings[0].Message, "renamed ") {
		t.Fatalf("findings = %+v", findings)
	}
	data, _ := os.ReadFile(l.Path)
	for _, want := range []string{"# mine", "autoload_gpu: false", "new: true # keep"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("missing %q in:\n%s", want, data)
		}
	}
	if strings.Contains(string(data), "old:") {
		t.Errorf("the old key is still there:\n%s", data)
	}
}

func TestFixDropsAnOldKeyWhenTheNewOneIsSet(t *testing.T) {
	declareRenamed(t)
	l := writeLayer(t, "config.yaml", "user", "test:\n  renamed:\n    old: true\n    new: false\n")
	fixRenames(checkLayerFile(l), fixOptions{})
	got := config.ReadConfigKey(l.Path, "test.renamed.new")
	if got != "false" || config.ReadConfigKey(l.Path, "test.renamed.old") != "" {
		t.Errorf("new = %q", got)
	}
}

func TestOldNameCannotBeSet(t *testing.T) {
	declareRenamed(t)
	if !refuseOldName("test.renamed.old") || !refuseOldName("test.renamed.gone") || refuseOldName("test.renamed.new") {
		t.Error("an old or removed name is refused, a live one is not")
	}
}

func TestFixKeepOldCopiesTheValueAndLeavesTheOldName(t *testing.T) {
	declareRenamed(t)
	l := writeLayer(t, "config.yaml", "user", "test:\n  renamed:\n    old: true\n")
	got := fixRenames(checkLayerFile(l), fixOptions{keepOld: true})
	if len(got) != 1 || !got[0].Fixed || !strings.Contains(got[0].Message, "copied test.renamed.old as test.renamed.new; the old name stays") {
		t.Fatalf("findings = %+v", got)
	}
	if config.ReadConfigKey(l.Path, "test.renamed.old") != "true" || config.ReadConfigKey(l.Path, "test.renamed.new") != "true" {
		t.Error("both names should be in the file")
	}

	// The kept old name is information, not a deprecation, so --strict passes.
	again, _ := config.ReadLayer(l.Path, "user")
	info := checkLayerFile(again)
	if len(info) != 1 || info[0].Deprecated || info[0].Problem || !strings.Contains(info[0].Message, "kept beside test.renamed.new for older versions") {
		t.Fatalf("kept key = %+v", info)
	}
	if again := fixRenames(info, fixOptions{keepOld: true}); again[0].Fixed {
		t.Error("--keep-old rewrote a key that is already kept")
	}

	// A plain --fix drops it once older versions are gone.
	fixRenames(info, fixOptions{})
	if config.ReadConfigKey(l.Path, "test.renamed.old") != "" || config.ReadConfigKey(l.Path, "test.renamed.new") != "true" {
		t.Error("a plain fix should drop the old name and keep the new one")
	}
}

func TestADifferingOldValueStaysADeprecation(t *testing.T) {
	declareRenamed(t)
	l := writeLayer(t, "config.yaml", "user", "test:\n  renamed:\n    old: true\n    new: false\n")
	got := checkLayerFile(l)
	if len(got) != 1 || !got[0].Deprecated || !strings.Contains(got[0].Message, "also set to a different value") {
		t.Errorf("findings = %+v", got)
	}
}

func TestFixDryRunWritesNothing(t *testing.T) {
	declareRenamed(t)
	l := writeLayer(t, "config.yaml", "user", "test:\n  renamed:\n    old: true\n")
	got := fixRenames(checkLayerFile(l), fixOptions{dryRun: true})
	if !got[0].Fixed || !strings.Contains(got[0].Message, "would be renamed to test.renamed.new") {
		t.Errorf("finding = %+v", got[0])
	}
	if config.ReadConfigKey(l.Path, "test.renamed.old") != "true" || config.ReadConfigKey(l.Path, "test.renamed.new") != "" {
		t.Error("a dry run changed the file")
	}
}

func TestCheckReportsAFileThatCannotBeRead(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	path, err := config.GetUserConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("build:\n  ncpu: 4\n bad\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	layers, bad, err := checkTargetLayers("user")
	if err != nil || len(layers) != 0 {
		t.Fatalf("layers = %v, err = %v", layers, err)
	}
	got := badFileFindings(bad)
	if len(got) != 1 || !got[0].Problem || !strings.HasPrefix(got[0].Where, path+":") {
		t.Errorf("findings = %+v", got)
	}
}
