package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/capsule"
	"github.com/condatainer/condatainer/internal/artifact/key"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/settings/settingstest"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// newProject builds a project root with cnt-lock/ and chdirs into it, so the
// commands exercise their own upward root discovery.
func newProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, lock.DirName), 0o775); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	projectDir = ""
	t.Cleanup(func() { projectDir = "" })
	return root
}

func writeScript(t *testing.T, root, rel, body string) {
	t.Helper()
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o775); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/bash\n"+body), 0o664); err != nil {
		t.Fatal(err)
	}
}

// vendorArtifact puts a verifiable artifact into cnt-lock/provenance/ and returns
// its relative path, standing in for a selection that already happened.
func vendorArtifact(t *testing.T, root, name, recipe string) string {
	t.Helper()
	manifest := meta.Manifest{
		SchemaVersion: meta.SchemaVersion,
		Name:          name,
		Type:          artifact.TypeApp,
		BuildType:     "script",
		// This host, in uname form: a fixture claiming another architecture
		// would be refused by restore's platform check before anything else.
		Platform: meta.NativePlatform(),
		Source:   meta.Source{Files: []string{meta.RecipeFileName}},
	}
	derived, err := key.Generate(manifest, key.Sources{meta.RecipeFileName: []byte(recipe)})
	if err != nil {
		t.Fatal(err)
	}
	manifest.Keys = derived.Keys()
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	relative, err := lock.StageEntry(root, capsule.EntryName(name, manifest.Keys.Identity.Digest()),
		map[string][]byte{meta.FileName: data, meta.RecipeFileName: []byte(recipe)})
	if err != nil {
		t.Fatal(err)
	}
	return relative
}

// resetFlags returns every project flag to its default. Cobra builds the
// command tree once, so a flag set by one test would otherwise persist into the
// next and make it pass for the wrong reason.
func resetFlags(cmd *cobra.Command) {
	cmd.Flags().VisitAll(func(f *pflag.Flag) {
		if list, ok := f.Value.(pflag.SliceValue); ok {
			_ = list.Replace(nil)
		} else {
			_ = f.Value.Set(f.DefValue)
		}
		f.Changed = false
	})
	for _, child := range cmd.Commands() {
		resetFlags(child)
	}
}

// run executes the project command tree with args and captures stdout.
func run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	settingstest.ClearFlags(t)
	resetFlags(projectCmd)
	stdout := os.Stdout
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = write

	rootCmd.SetArgs(args)
	runErr := rootCmd.Execute()

	write.Close()
	os.Stdout = stdout
	var out strings.Builder
	buf := make([]byte, 4096)
	for {
		n, readErr := read.Read(buf)
		out.Write(buf[:n])
		if readErr != nil {
			break
		}
	}
	read.Close()
	return out.String(), runErr
}

func TestProjectFlagSelectsTheNamedRoot(t *testing.T) {
	root := newProject(t)
	writeScript(t, root, "run.sh", "#DEP: star/2.7.11b\nrun\n")
	artifact := vendorArtifact(t, root, "star/2.7.11b", "echo star\n")
	base := vendorArtifact(t, root, "ubuntu24/base", "echo base\n")
	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(artifact)
	l.Pins[lock.BaseKey] = pinOf(base)
	if err := lock.Publish(root, l); err != nil {
		t.Fatal(err)
	}

	elsewhere := t.TempDir()
	t.Chdir(elsewhere)
	if _, err := run(t, "project", "validate", "--lock-only", "--project", root); err != nil {
		t.Fatalf("--project did not select the named root: %v", err)
	}
}

// runConsole captures what utils.Print* writes, which is stderr — run captures
// stdout, where only --json output lands.
func runConsole(t *testing.T, args ...string) (string, error) {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = write

	_, runErr := run(t, args...)

	write.Close()
	os.Stderr = stderr
	var out strings.Builder
	buf := make([]byte, 4096)
	for {
		n, readErr := read.Read(buf)
		out.Write(buf[:n])
		if readErr != nil {
			break
		}
	}
	read.Close()
	return out.String(), runErr
}

// --validate reads a .sqf; anything else is refused before it reads a byte.
func TestInspectValidateRefusesAnythingButASquashFS(t *testing.T) {
	img := filepath.Join(t.TempDir(), "env.img")
	if err := os.WriteFile(img, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := runConsole(t, "inspect", img, "--validate")
	if err == nil {
		t.Fatalf("--validate accepted an .img:\n%s", out)
	}
	if !strings.Contains(err.Error(), "--validate reads a .sqf") {
		t.Errorf("error = %v", err)
	}
}

// A file whose content is not what its extension says is refused before any of its page is printed.
func TestInspectRefusesAFileOfAnotherFormat(t *testing.T) {
	for name, want := range map[string]string{
		"a.sqf": "is not SquashFS",
		"a.sif": "is not SIF",
		"a.img": "is not ext3",
	} {
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, []byte("just text"), 0o644); err != nil {
			t.Fatal(err)
		}
		out, err := runConsole(t, "inspect", path, "--validate=false")
		if err == nil || !strings.HasSuffix(err.Error(), want) || strings.Contains(out, "Path:") {
			t.Errorf("%s: err = %v, output %q, want %q and no page", name, err, out, want)
		}
	}
}

// A submitted job re-runs create from the name alone, so everything that changes
// what it builds or where it lands travels as a flag; submission and mode flags
// do not.
func TestCreateJobFlagsCarryWhatChangesTheBuild(t *testing.T) {
	savedSources, savedLayer := createSources, createLayer
	settingstest.ClearFlags(t)
	t.Cleanup(func() {
		createSources, createLayer = savedSources, savedLayer
		createFlagSet.VisitAll(func(f *pflag.Flag) { f.Changed = false })
	})
	createSources, createLayer = []string{"lab"}, "u"
	args := []string{"-c", "conda-forge", "-c", "bioconda", "--block-size", "256k", "--data-block-size", "1m", "--always-submit", "data", "--no-submit"}
	if err := createFlagSet.Parse(args); err != nil {
		t.Fatal(err)
	}

	got := strings.Join(createJobFlags(), " ")
	want := "--source lab --layer u --block-size 256k --channel conda-forge --channel bioconda --data-block-size 1m"
	if got != want {
		t.Errorf("flags = %q, want %q", got, want)
	}
}

func TestPrintSymlinksWarnsForScriptsAndNotesFolders(t *testing.T) {
	out, _ := stderrOf(t, func() error {
		printSymlinks([]string{"a/step.sh", "b.sh"}, []string{"data", "results"})
		return nil
	})
	for _, want := range []string{"Symlinked scripts are not locked: a/step.sh, b.sh", "Symlinked folders skipped: data, results"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %q", want, out)
		}
	}
	if out, _ := stderrOf(t, func() error { printSymlinks(nil, nil); return nil }); out != "" {
		t.Errorf("nothing skipped printed %q", out)
	}
}

// A pin no script declares is a problem of `project validate`.
func TestProjectProblemsNamesAStalePin(t *testing.T) {
	l := lock.New()
	l.Pins["star/2.7.11b"] = lock.PinEntry{Artifacts: map[string]string{"amd64": "x"}}
	l.Pins[lock.BaseKey] = lock.PinEntry{Artifacts: map[string]string{"amd64": "b"}}
	got := projectProblems(l, nil, &lock.ScanResult{}, nil)
	if len(got) != 1 || got[0] != "star/2.7.11b is pinned, but no script declares it" {
		t.Errorf("problems = %v", got)
	}
}

// A pin only a #SLOT: names is marked in the listing, and a pin a #DEP: also names is not.
func TestMarkSlotOnlyPins(t *testing.T) {
	root := newProject(t)
	writeScript(t, root, "run.sh", "#SLOT: genome default=a/genome/1 choices=a/genome/1,c/genome/2\n#DEP: samtools/1.24\nrun\n")
	pins := []pinReport{{Request: "a/genome/1"}, {Request: "c/genome/2"}, {Request: "samtools/1.24"}, {Request: "build-essential", Manual: true}}

	markSlotOnly(root, pins)
	got := []bool{pins[0].SlotOnly, pins[1].SlotOnly, pins[2].SlotOnly, pins[3].SlotOnly}
	if want := []bool{true, true, false, false}; !slices.Equal(got, want) {
		t.Errorf("slot-only marks = %v, want %v", got, want)
	}
	doc := pinsDoc(root, pins)
	if !doc.Pins[0].SlotOnly || doc.Pins[2].SlotOnly {
		t.Errorf("the pins document lost the mark: %+v", doc.Pins)
	}
}

// A build says where it is: a path in the project, a layer, or a full path.
func TestBuildAt(t *testing.T) {
	images, err := config.GetWritableImagesDir()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	elsewhere := filepath.Join(t.TempDir(), "star.sqf")
	identity := meta.KeyRef{SHA256: strings.Repeat("ab", 32)}
	installed := filepath.Join(images, "star--2.7.sqf")
	for path, where := range map[string]string{
		filepath.Join(root, "overlays", "star.sqf"): " (overlays/star.sqf)",
		installed: config.LayerNote(installed),
		elsewhere: " (" + elsewhere + ")",
	} {
		if got, want := buildAt(root, "star/2.7", identity, path), "star/2.7@abababababab"+where; got != want {
			t.Errorf("buildAt(%s) = %q, want %q", path, got, want)
		}
	}
	if config.LayerNote(installed) == "" {
		t.Error("the images directory is in no layer")
	}
}

// Every command that changes the lock waits for another that is changing it.
// set-distro first needs an installed base.
func TestCommandsThatChangeTheLockWait(t *testing.T) {
	root := newProject(t)
	for _, args := range [][]string{
		{"lock"}, {"pin", "star/2.7.11b"}, {"unpin", "star/2.7.11b"}, {"set-match", "identity"},
		{"registry", "set", "ghcr.io/lab/project"}, {"registry", "unset"}, {"ignore", "old.sh"},
	} {
		_, held, err := lock.LoadForWrite(t.Context(), root)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			run(t, append([]string{"project"}, args...)...) //nolint:errcheck
		}()
		select {
		case <-done:
			t.Errorf("project %s did not wait", strings.Join(args, " "))
		case <-time.After(150 * time.Millisecond):
		}
		held.Close()
		<-done
	}
}
