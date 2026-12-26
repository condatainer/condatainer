package cmd

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/project/projecttest"
	"github.com/condatainer/condatainer/internal/runtime/mount"
	"github.com/condatainer/condatainer/internal/runtime/runscript"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/testenv"
)

// runContext reads the script's run header, as run does, and resolves it through the standing project.
func runContext(t *testing.T, script string) (*projectContext, error) {
	t.Helper()
	return projectRunContext(context.Background(), script, readRunHeader(t, script), false)
}

// A script outside any project keeps today's behaviour untouched.
func TestProjectRunContextIgnoresANonProjectScript(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "run.sh")
	writeScript(t, dir, "run.sh", "#DEP: star/2.7.11b\nrun\n")
	t.Chdir(dir)

	got, err := runContext(t, script)
	if err != nil {
		t.Fatal(err)
	}
	if got != nil {
		t.Fatalf("context = %#v, want none outside a project", got)
	}
}

// A script the lock ignore list leaves out resolves its declarations as a script outside the project.
func TestProjectRunContextIgnoresAScriptTheProjectIgnores(t *testing.T) {
	root := newProject(t)
	writeScript(t, root, "legacy/run.sh", "#DEP: star/2.7.11b\nrun\n")
	writeScript(t, root, lock.DirName+"/ignore", "/legacy\n")

	got, err := runContext(t, filepath.Join(root, "legacy/run.sh"))
	if err != nil || got != nil {
		t.Fatalf("context = %#v, %v; want none", got, err)
	}
}

// A .gitignore that cannot be read is a warning, and the script still runs with the project's pins.
func TestProjectRunContextWarnsOfAnUnreadableGitignore(t *testing.T) {
	root := newProject(t)
	writeScript(t, root, "run.sh", "#DEP: env.img\nrun\n")
	writeScript(t, root, "env.img", "")
	if err := os.Mkdir(filepath.Join(root, ".gitignore"), 0o755); err != nil {
		t.Fatal(err)
	}

	var got *projectContext
	warned, err := stderrOf(t, func() (err error) {
		got, err = runContext(t, filepath.Join(root, "run.sh"))
		return err
	})
	if err != nil || got == nil {
		t.Fatalf("context = %#v, %v; want the project's", got, err)
	}
	if strings.Count(warned, "its rules are not applied") != 1 {
		t.Errorf("warned %q, want one warning", warned)
	}
}

// The project is the current directory, so naming a project's script from
// outside resolves by name exactly as an unlocked script does. This is what
// replaced --no-project: `cd` elsewhere is the opt-out.
func TestProjectRunContextIgnoresAScriptNamedFromOutside(t *testing.T) {
	root := newProject(t)
	writeScript(t, root, "run.sh", "#DEP: star/2.7.11b\nrun\n")
	t.Chdir(t.TempDir())

	got, err := runContext(t, filepath.Join(root, "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if got != nil {
		t.Fatalf("context = %#v, want none from outside the root", got)
	}
}

// Only the directory holding cnt-lock/ is the root; a subdirectory is not.
func TestProjectRunContextFindsAProjectFromASubdirectory(t *testing.T) {
	root := newProject(t)
	writeScript(t, root, "scripts/run.sh", "#DEP: env.img\nrun\n")
	writeScript(t, root, "scripts/env.img", "")
	if err := lock.Publish(root, lock.New()); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Join(root, "scripts"))

	got, err := runContext(t, "run.sh")
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("a subdirectory of a project was not recognized as standing in it")
	}
	if got.Root != root {
		t.Fatalf("context.Root = %q, want %q", got.Root, root)
	}
}

// Inside a project a declaration nothing pins or installs is fatal. `project restore` supplies only what is pinned, so it is not named.
func TestProjectRunContextRefusesAnUnansweredDeclaration(t *testing.T) {
	root := newProject(t)
	writeScript(t, root, "run.sh", "#DEP: star/2.7.11b\nrun\n")
	t.Chdir(root)

	got, err := runContext(t, filepath.Join(root, "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	// A slot's overlay is in the same list.
	slots := &errSlotUnresolved{Unresolved: []project.Unresolved{{Request: "r/4.4.3", Slot: "r", Missing: true, Note: "not pinned"}}}
	want := []string{"missing overlays:\n  - star/2.7.11b  (not pinned)\n  - r/4.4.3 (slot r)  (not pinned)"}
	if refusals := projectRefusals(got, slots); !slices.Equal(refusals, want) {
		t.Errorf("refusals = %q, want %q", refusals, want)
	}
}

// An unpinnable declaration is mounted as the file it names, so a
// project carrying only those runs with no selections at all.
func TestProjectRunContextMountsUnpinnableDeclarations(t *testing.T) {
	root := newProject(t)
	writeScript(t, root, "run.sh", "#DEP: env.img\nrun\n")
	writeScript(t, root, "env.img", "")
	if err := lock.Publish(root, lock.New()); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)

	got, err := runContext(t, filepath.Join(root, "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("no project context inside a project")
	}
	want := filepath.Join(root, "env.img")
	if len(got.Overlays) != 1 || got.Overlays[0] != want {
		t.Fatalf("overlays = %v, want %q", got.Overlays, want)
	}
}

// A relative file that is not beside the script is read from the working directory.
func TestProjectRunContextReadsAFileFromTheWorkingDirectory(t *testing.T) {
	root := newProject(t)
	writeScript(t, root, "scripts/align.sh", "#DEP: overlays/tool.img\nrun\n")
	writeScript(t, root, "overlays/tool.img", "")
	if err := lock.Publish(root, lock.New()); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)

	got, err := runContext(t, filepath.Join(root, "scripts", "align.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("a subdirectory script did not find the project above it")
	}
	want := filepath.Join(root, "overlays", "tool.img")
	if len(got.Overlays) != 1 || got.Overlays[0] != want {
		t.Fatalf("overlays = %v, want %q", got.Overlays, want)
	}
}

// A dry run names a dependency the real run would stop at.
func TestDryRunRefusalsNamesAMissingDependency(t *testing.T) {
	dir := t.TempDir()
	writeScript(t, dir, "run.sh", "#DEP: star/2.7.11b\nrun\n")

	got := dryRunRefusals(context.Background(), "", readRunHeader(t, filepath.Join(dir, "run.sh")), nil, nil, nil, nil)
	if len(got) != 1 || got[0] != "missing overlays: star/2.7.11b" {
		t.Fatalf("refusals = %q, want the missing star/2.7.11b", got)
	}
}

// Directives that could not be parsed and blank lines in the array file stop the run before its dependencies are read.
func TestDryRunRefusalsNamesWhatStopsTheRunBeforeItsDependencies(t *testing.T) {
	specs := &scheduler.ScriptSpecs{HasDirectives: true, SpecErr: errors.New("--ntasks=x: not a whole number")}
	array := &scheduler.ArraySpec{BlankLines: []int{3}}

	got := dryRunRefusals(context.Background(), "", runscript.Header{}, specs, array, &projectContext{}, []string{"--array"})
	if len(got) != 2 || !strings.Contains(got[0], "--ntasks=x") || !strings.Contains(got[1], "blank lines (line 3)") {
		t.Fatalf("refusals = %q, want the directives, then the blank lines", got)
	}
}

func TestDryRunRefusalsAcceptsARunnableScript(t *testing.T) {
	dir := t.TempDir()
	writeScript(t, dir, "run.sh", "run\n")

	if got := dryRunRefusals(context.Background(), "", readRunHeader(t, filepath.Join(dir, "run.sh")), nil, nil, nil, nil); len(got) != 0 {
		t.Fatalf("refusals = %q, want none", got)
	}
}

// The project folder may be reached through a symlink. A script that is one, or is below one, is not covered.
func TestProjectRunContextAndSymlinks(t *testing.T) {
	root, outside := newProject(t), t.TempDir()
	if err := lock.Publish(root, lock.New()); err != nil {
		t.Fatal(err)
	}
	writeScript(t, root, "src/real.sh", "#DEP: ./env.img\nrun\n")
	writeScript(t, root, "src/env.img", "")
	writeScript(t, outside, "away.sh", "#DEP: star/2.7.11b\nrun\n")
	real := filepath.Join(root, "src/real.sh")
	links := map[string]string{
		filepath.Join(outside, "alias"):   root,
		filepath.Join(outside, "home.sh"): real,
		filepath.Join(root, "in.sh"):      real,
		filepath.Join(root, "dir"):        filepath.Join(root, "src"),
		filepath.Join(root, "out.sh"):     filepath.Join(outside, "away.sh"),
	}
	for link, target := range links {
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	for script, covered := range map[string]bool{
		real: true,
		filepath.Join(outside, "alias/src/real.sh"): true,
		filepath.Join(outside, "home.sh"):           false,
		filepath.Join(outside, "away.sh"):           false,
		filepath.Join(root, "in.sh"):                false,
		filepath.Join(root, "dir/real.sh"):          false,
		filepath.Join(root, "out.sh"):               false,
	} {
		got, err := runContext(t, script)
		if err != nil || (got != nil) != covered {
			t.Errorf("%s: context %#v, %v; covered should be %v", script, got, err, covered)
			continue
		}
		if want := filepath.Join(root, "src/env.img"); covered && !slices.Equal(got.Overlays, []string{want}) {
			t.Errorf("%s: overlays = %v, want %s", script, got.Overlays, want)
		}
	}
}

// A slot's default and choices are pinned by the project, and a run mounts none of them unless the slot binds one.
func TestProjectRunContextMountsNoSlotOverlay(t *testing.T) {
	root := newProject(t)
	writeScript(t, root, "run.sh", "#SLOT: genome default=a/genome/1 choices=a/genome/1,c/genome/2\n#DEP: env.img\nrun\n")
	writeScript(t, root, "env.img", "")
	if err := lock.Publish(root, lock.New()); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)

	got, err := runContext(t, filepath.Join(root, "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, "env.img"); got == nil || len(got.Overlays) != 1 || got.Overlays[0] != want {
		t.Fatalf("overlays = %v, want only %q", got, want)
	}
}

// Each mount takes the place of its #DEP: line, and a file named twice mounts once.
func TestPlaceDeclaredFollowsTheLines(t *testing.T) {
	lines := []projectLine{{Written: "zeta/2", Key: "zeta/2", Line: 2}, {Written: "ref.sqf", Key: "path:step01/ref.sqf", Line: 3},
		{Written: "alpha/1", Key: "alpha/1", Line: 4}, {Written: "zeta/2", Key: "zeta/2", Line: 5}}
	mounts := []project.Mount{{Request: "alpha/1", Path: "/img/alpha.sqf"}, {Request: "path:step01/ref.sqf", Path: "/p/ref.sqf"}, {Request: "zeta/2", Path: "/img/zeta.sqf"}}
	got := mount.InHeaderOrder(placeDeclared(lines, mounts))
	if want := []string{"/img/zeta.sqf", "/p/ref.sqf", "/img/alpha.sqf"}; !slices.Equal(got, want) {
		t.Errorf("overlays = %v, want %v", got, want)
	}
}

// A file a script writes is looked for beside the script, then in the working directory, and with no pin it mounts marked. A typed one is read from the working directory.
func TestPlanSlotsFindsAFileBesideTheScript(t *testing.T) {
	root := newProject(t)
	writeScript(t, root, "step01/run.sh", "#SLOT: ref default=./ref.sqf\nrun\n")
	if err := lock.Publish(root, lock.New()); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(root, "step01", "run.sh")
	header := readRunHeader(t, script)

	for value, want := range map[string]string{"": "step01/ref.sqf (slot ref): not found", "ref=./other.sqf": "other.sqf (slot ref): not found"} {
		var values []string
		if value != "" {
			values = []string{value}
		}
		if _, err := planSlots(context.Background(), header, values, script, true); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want %s", value, err, want)
		}
	}
}

// A project run mounts a file with no pin, from beside the script before the working directory, and marks it unless it is writable.
func TestProjectRunContextMountsAFileWithNoPin(t *testing.T) {
	root := newProject(t)
	writeScript(t, root, "step01/run.sh", "#DEP: ref.sqf\n#DEP: shared.sqf\n#DEP: env.img\nrun\n")
	for _, file := range []string{"step01/ref.sqf", "ref.sqf", "shared.sqf", "env.img"} {
		writeScript(t, root, file, "")
	}
	if err := lock.Publish(root, lock.New()); err != nil {
		t.Fatal(err)
	}

	got, err := runContext(t, filepath.Join(root, "step01", "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(root, "step01", "ref.sqf"), filepath.Join(root, "shared.sqf"), filepath.Join(root, "env.img")}
	if !slices.Equal(got.Overlays, want) {
		t.Errorf("overlays = %v, want %v", got.Overlays, want)
	}
	out := captureFile(t, &os.Stdout, func() { projectDryDependencies(dryLine{ok: true, text: "base"}, got) })
	for _, line := range []string{"0 pinned, 2 not pinned", "ref.sqf  (not pinned)", "shared.sqf  (not pinned)", "env.img\n"} {
		if !strings.Contains(out, line) {
			t.Errorf("dry run lacks %q:\n%s", line, out)
		}
	}
}

// A dry run in a project lists a line nothing answers beside the others, instead of stopping at it.
func TestProjectDryRunListsAMissingLine(t *testing.T) {
	root := newProject(t)
	writeScript(t, root, "run.sh", "#DEP: star/2.7.11b\nrun\n")
	t.Chdir(root)
	script := filepath.Join(root, "run.sh")
	header := readRunHeader(t, script)

	projectRun, err := projectRunContext(context.Background(), script, header, true)
	if err != nil {
		t.Fatal(err)
	}
	out := captureFile(t, &os.Stdout, func() { projectDryDependencies(dryLine{ok: true, text: "base"}, projectRun) })
	for _, want := range []string{"0 pinned, 0 not pinned, 1 missing", "star/2.7.11b", "(not installed, not pinned)"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry run lacks %q:\n%s", want, out)
		}
	}
	reasons := dryRunRefusals(context.Background(), script, header, nil, nil, projectRun, nil)
	if len(reasons) != 1 || reasons[0] != "missing overlays: star/2.7.11b" {
		t.Errorf("refusals = %q", reasons)
	}
}

// A line with no pin of its own is marked, whether its mount borrows a pin or takes what is installed.
func TestMountTargetMarksALineWithNoPinOfItsOwn(t *testing.T) {
	identity := "sha256:b18aa0da7937f2935760ec73462653c0260563da70f07d3369656316c62ec51d"
	for want, m := range map[string]project.Mount{
		"samtools/1.24@b18aa0da7937":                     {Name: "samtools/1.24", Identity: identity},
		"samtools/1.24@b18aa0da7937  (not pinned)":       {Name: "samtools/1.24", Identity: identity, Borrowed: true},
		"samtools/1.24  (not pinned)":                    {Name: "samtools/1.24", Live: true},
		"tool/1":                                         {Name: "tool/1", Path: "/p/env.img", Unpinned: true},
		"samtools/1.24@b18aa0da7937  (equivalent build)": {Name: "samtools/1.24", Identity: "sha256:0", Found: identity},
	} {
		if got := mountTarget(m); got != want {
			t.Errorf("mountTarget(%+v) = %q, want %q", m, got, want)
		}
	}
}

// A changed file is there, so a dry run does not call it missing.
func TestUnresolvedOverlaysTellAChangedFileFromAMissingOne(t *testing.T) {
	missing, changed := unresolvedOverlays([]project.Unresolved{
		{Request: "samtools/1.24", Missing: true},
		{Request: "path:ref.sqf", Changed: "ref.sqf"},
	})
	if !slices.Equal(missing, []string{"samtools/1.24"}) || !slices.Equal(changed, []string{"changed files: ref.sqf"}) {
		t.Errorf("missing = %q, changed = %q", missing, changed)
	}
}

// A run says when the lock of a project it does not use covers the script, and says nothing where the project was chosen.
func TestWarnOtherProject(t *testing.T) {
	other := newProject(t)
	writeScript(t, other, "names.sh", "echo hi\n")
	script := filepath.Join(other, "names.sh")
	said := func() string {
		read, write, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		stderr := os.Stderr
		os.Stderr = write
		warnOtherProject(script, "names.sh")
		os.Stderr = stderr
		write.Close()
		out, err := io.ReadAll(read)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}

	if got := said(); got != "" {
		t.Errorf("inside its own project: %q", got)
	}
	t.Chdir(t.TempDir())
	if got := said(); !strings.Contains(got, "belongs to the project at") {
		t.Errorf("from outside: %q", got)
	}
	prev := noProjectRequested
	t.Cleanup(func() { noProjectRequested = prev })
	noProjectRequested = true
	if got := said(); got != "" {
		t.Errorf("with --no-project: %q", got)
	}
}

// A dry run lists the pinned env.sqf under the .img a script mounts, and refuses a changed one.
func TestDryRunRefusesAChangedSnapshotUnderAnImg(t *testing.T) {
	root := newProject(t)
	if err := lock.Publish(root, lock.New()); err != nil {
		t.Fatal(err)
	}
	projecttest.PinEnv(t, root, "env.sqf", "one")
	// The magic number and the journal feature make it ext3.
	img := make([]byte, 2048)
	binary.LittleEndian.PutUint16(img[1080:], 0xEF53)
	binary.LittleEndian.PutUint32(img[1116:], 0x4)
	if err := os.WriteFile(filepath.Join(root, "env.img"), img, 0o644); err != nil {
		t.Fatal(err)
	}
	writeScript(t, root, "run.sh", "#DEP: ./env.img\nrun\n")
	script := filepath.Join(root, "run.sh")
	header := readRunHeader(t, script)
	preview := func() (listed, refused string) {
		t.Helper()
		projectRun, err := projectRunContext(context.Background(), script, header, true)
		if err != nil {
			t.Fatal(err)
		}
		listed = captureFile(t, &os.Stdout, func() { projectDryDependencies(dryLine{ok: true, text: "base"}, projectRun) })
		return listed, strings.Join(dryRunRefusals(context.Background(), script, header, nil, nil, projectRun, nil), "\n")
	}

	if listed, refused := preview(); !strings.Contains(listed, "1 pinned, 0 not pinned") || !strings.Contains(listed, "env.sqf") || refused != "" {
		t.Errorf("matching: listed %q, refused %q", listed, refused)
	}
	projecttest.WriteEnv(t, filepath.Join(root, "env.sqf"), "two")
	if listed, refused := preview(); !strings.Contains(listed, "differs from the pinned env") || refused != "changed files: env.sqf" {
		t.Errorf("changed: listed %q, refused %q", listed, refused)
	}
}

// A dry run names the project once, in its summary, also for a script the lock does not cover.
func TestDryRunNamesTheProjectOnce(t *testing.T) {
	root := newProject(t)
	if err := lock.Publish(root, lock.New()); err != nil {
		t.Fatal(err)
	}
	writeScript(t, root, "in.sh", "#DEP: star/2.7.11b\nrun\n")
	writeScript(t, root, "ignored.sh", "#DEP: star/2.7.11b\nrun\n")
	if err := os.WriteFile(".gitignore", []byte("ignored.sh\n"), 0o664); err != nil {
		t.Fatal(err)
	}
	oldAnnounced := projectAnnounced
	t.Cleanup(func() { projectAnnounced, runDryRun = oldAnnounced, false })

	for script, want := range map[string]string{
		"in.sh":      "Project: " + root + "\n",
		"ignored.sh": "Project: " + root + " (script not locked)\n",
	} {
		projectAnnounced = false
		var stdout string
		console, _ := stderrOf(t, func() error {
			var err error
			stdout, err = run(t, "run", "--dry-run", script)
			return err
		})
		if strings.Count(stdout, want) != 1 || strings.Contains(console, "Project detected") {
			t.Errorf("%s: want %q once on stdout and nothing on the console\nstdout:\n%s\nconsole:\n%s", script, want, stdout, console)
		}
	}
}

// A script outside the root runs as one the lock does not cover, from inside the project and with --project.
func TestProjectRunContextTakesAScriptOutsideTheRoot(t *testing.T) {
	root := newProject(t)
	if err := lock.Publish(root, lock.New()); err != nil {
		t.Fatal(err)
	}
	elsewhere := t.TempDir()
	writeScript(t, elsewhere, "run.sh", "#DEP: star/2.7.11b\nrun\n")
	t.Cleanup(func() { projectRootFlag, projectAnnounced = "", false })

	for _, project := range []string{"", root} {
		projectAnnounced = false
		if err := applyProjectFlag(project); err != nil {
			t.Fatal(err)
		}
		if project != "" {
			t.Chdir(elsewhere)
		}
		var got *projectContext
		console, err := stderrOf(t, func() (err error) {
			got, err = runContext(t, filepath.Join(elsewhere, "run.sh"))
			return err
		})
		if err != nil || got != nil {
			t.Fatalf("--project %q: context = %#v, %v, want none", project, got, err)
		}
		if !strings.Contains(console, "(script not locked)") {
			t.Errorf("--project %q: the console does not mark the script: %q", project, console)
		}
	}
}

func TestDryRunRefusesAnOverlayOfAnotherFormat(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for name, content := range map[string]string{"good.sqf": testenv.SquashFSHeader, "junk.sqf": "junk"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeScript(t, dir, "run.sh", "#DEP: ./good.sqf\n#DEP: ./junk.sqf\nrun\n")
	script := filepath.Join(dir, "run.sh")
	got := strings.Join(dryRunRefusals(context.Background(), script, readRunHeader(t, script), nil, nil, nil, nil), "\n")
	if got != "./junk.sqf is not SquashFS" {
		t.Errorf("refusals = %q", got)
	}
}
