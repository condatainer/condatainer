package helper

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/project/projecttest"
	"github.com/condatainer/condatainer/internal/runtime/mount"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/jobrequest"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/settings/settingstest"
	"github.com/condatainer/condatainer/internal/utils"
)

// CheckRequiredOverlays resolves a bare, distro-unprefixed name
// against what's already installed via catalog.SolveName, with no build and
// no "condatainer create" subprocess when a local overlay already satisfies
// it.
func TestCheckRequiredOverlaysReusesInstalled(t *testing.T) {
	recipesRoot := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(recipesRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("recipes/ubuntu24/rstudio-server.def",
		"#DESC:RStudio Server {version}\n#TARGET:ubuntu24/rstudio-server/{version}\n#PH: version values=2025.05.0-160,2026.09.0-174\n")

	imagesDir := t.TempDir()
	installedName := "ubuntu24--rstudio-server--2026.09.0-174.sqf"
	if err := os.WriteFile(filepath.Join(imagesDir, installedName), []byte{}, 0o644); err != nil {
		t.Fatal(err)
	}

	prevSources := config.Global.Sources
	prevPaths := config.GlobalDataPaths
	config.Global.Sources = []catalog.Spec{{Name: "test", Base: recipesRoot}}
	settingstest.Override(t, "default_distro", "ubuntu24")
	config.GlobalDataPaths.ImagesDirs = []string{imagesDir}
	config.ResetCatalog()
	t.Cleanup(func() {
		config.Global.Sources = prevSources
		config.GlobalDataPaths = prevPaths
		config.ResetCatalog()
	})

	var prep Preparation
	paths, err := CheckRequiredOverlays(context.Background(), t.TempDir(), []string{"rstudio-server"}, false, &prep)
	if err != nil {
		t.Fatalf("CheckRequiredOverlays: %v", err)
	}
	want := filepath.Join(imagesDir, installedName)
	if len(paths) != 1 || paths[0] != want {
		t.Errorf("paths = %v, want [%s] — should reuse the installed overlay with no build", paths, want)
	}
	if len(prep.Overlays) != 0 {
		t.Errorf("the job would create %v", prep.Overlays)
	}
}

// installOverlays makes the named empty overlay files the installed set and returns their folder.
func installOverlays(t *testing.T, files ...string) string {
	t.Helper()
	imagesDir := t.TempDir()
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(imagesDir, f), []byte{}, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	prevPaths := config.GlobalDataPaths
	config.GlobalDataPaths.ImagesDirs = []string{imagesDir}
	settingstest.Override(t, "default_distro", "ubuntu24")
	config.ResetCatalog()
	t.Cleanup(func() {
		config.GlobalDataPaths = prevPaths
		config.ResetCatalog()
	})
	return imagesDir
}

// An optional #DEP: mounts what an installed overlay satisfies and skips the rest. It never builds.
func TestResolveOptionalOverlaysSkipsWhatIsNotInstalled(t *testing.T) {
	installed := filepath.Join(installOverlays(t, "opencode--1.19.6.sqf"), "opencode--1.19.6.sqf")

	got, err := ResolveOptionalOverlays(context.Background(), t.TempDir(),
		[]string{"opencode/1", "codex", "opencode min=1.19"}, true)
	if err != nil {
		t.Fatal(err)
	}
	want := []OptionalMount{{"opencode/1", installed}, {"codex", ""}, {"opencode min=1.19", installed}}
	if !slices.Equal(got, want) {
		t.Errorf("mounts = %v, want %v", got, want)
	}
}

// Standing in a project, an optional name that no pin answers resolves by installed name, and one nothing answers is skipped.
func TestResolveOptionalOverlaysInAProject(t *testing.T) {
	installed := filepath.Join(installOverlays(t, "opencode--1.19.6.sqf"), "opencode--1.19.6.sqf")
	root := t.TempDir()
	if err := lock.Publish(root, lock.New()); err != nil {
		t.Fatal(err)
	}
	if standing, err := project.StandingAt(root); err != nil || standing == nil {
		t.Fatalf("StandingAt: standing = %v, err = %v; the test must stand in a project", standing, err)
	}

	got, err := ResolveOptionalOverlays(context.Background(), root, []string{"opencode", "codex"}, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []OptionalMount{{"opencode", installed}, {"codex", ""}}
	if !slices.Equal(got, want) {
		t.Errorf("mounts = %v, want %v", got, want)
	}
}

// A -o overlay the job would not find refuses the launch. A relative file is read from the job's directory.
func TestCheckOverlaysRefusesWhatTheJobWouldNotFind(t *testing.T) {
	installOverlays(t, "opencode--1.19.6.sqf")
	ctx := context.Background()
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, "extra.sqf"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CheckOverlays(ctx, cwd, []string{"opencode", "opencode/1.19.6:ro", "extra.sqf", "./extra.sqf:ro"}, false); err != nil {
		t.Errorf("present overlays: %v", err)
	}
	err := CheckOverlays(ctx, cwd, []string{"opencode", "codex", "gone.sqf:ro"}, false)
	if err == nil || !strings.HasSuffix(err.Error(), "not found: codex, gone.sqf") {
		t.Errorf("missing overlays: err = %v", err)
	}

	script := filepath.Join(cwd, "h.sh")
	if err := os.WriteFile(script, []byte("#!/bin/bash\n#TIME: 1h\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err = PlanRun(ctx, RunOptions{ScriptName: "h", ScriptPath: script, CWD: cwd, Overlays: []string{"codex"}, NoSubmit: true})
	if err == nil || !strings.Contains(err.Error(), "not found: codex") {
		t.Errorf("PlanRun: err = %v", err)
	}
}

// In a project a -o overlay answers to the lock, so a missing pinned file is refused as the lock refuses it.
func TestCheckOverlaysInAProject(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	if err := lock.Publish(root, lock.New()); err != nil {
		t.Fatal(err)
	}
	projecttest.PinEnv(t, root, "ref.sqf", "one")
	if err := CheckOverlays(ctx, root, []string{"ref.sqf"}, false); err != nil {
		t.Fatalf("pinned and here: %v", err)
	}
	if err := os.Remove(filepath.Join(root, "ref.sqf")); err != nil {
		t.Fatal(err)
	}
	err := CheckOverlays(ctx, root, []string{"ref.sqf"}, false)
	if err == nil || !strings.Contains(err.Error(), "ref.sqf  (pinned at ") {
		t.Errorf("pinned and missing: err = %v", err)
	}
}

// An optional line that names an overlay file is mounted when the file exists.
func TestResolveOptionalOverlaysReadsPaths(t *testing.T) {
	dir := installOverlays(t)
	present := filepath.Join(dir, "extra.sqf")
	if err := os.WriteFile(present, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "gone.sqf")

	got, err := ResolveOptionalOverlays(context.Background(), t.TempDir(), []string{present, missing}, true)
	if err != nil {
		t.Fatal(err)
	}
	want := []OptionalMount{{present, present}, {missing, ""}}
	if !slices.Equal(got, want) {
		t.Errorf("mounts = %v, want %v", got, want)
	}
}

// The #DEP: and #SLOT: lines mount in the order written, required and optional together, and a skipped line leaves no gap.
func TestDeclaredOverlaysFollowTheWrittenOrder(t *testing.T) {
	lines := []mount.DepLine{
		{Path: "a", Line: 2}, {Path: "b", Optional: true, Line: 3}, {Path: "c", Line: 6}, {Path: "d", Optional: true, Line: 7}, {Path: "e", Optional: true, Line: 8},
	}
	required := []string{"/img/a", "/img/c"}
	optional := []OptionalMount{{"b", "/img/b"}, {"d", ""}, {"e", "/img/e"}}
	slot := func(line int, path string) SlotMount {
		return SlotMount{Binding: mount.Binding{Decl: mount.Decl{Line: line}}, Path: path}
	}

	// A slot written between two lines mounts between them: here r sits before the line of c, as r sits before r-build-essential.
	got := declaredOverlays(lines, required, optional, []SlotMount{slot(5, "/img/r"), slot(9, "/img/last")})
	if want := []string{"/img/a", "/img/b", "/img/r", "/img/c", "/img/e", "/img/last"}; !slices.Equal(got, want) {
		t.Errorf("overlays = %v, want %v", got, want)
	}
	if got := declaredOverlays(nil, nil, nil, nil); len(got) != 0 {
		t.Errorf("no lines = %v, want nothing", got)
	}
}

// The wrapper calls condatainer by the path it is given, and never the one on PATH.
// A TERM sent to the wrapper while the container command runs is forwarded to
// it, and the wrapper waits for it to exit before recording done.
func TestWrapperForwardsTermAndWaits(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "events")
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if err := os.MkdirAll(filepath.Join(dir, "it's here"), 0o755); err != nil {
		t.Fatal(err)
	}
	exe := write("it's here/condatainer", "#!/bin/bash\ncase \"$1 $2\" in\n\"_helper pick-port\") echo 12345;;\n\"_helper done\") echo \"done $*\" >> "+log+";;\nesac\n")
	write("condatainer", "#!/bin/bash\necho wrong-condatainer $* >> "+log+"\n")
	child := write("child.sh", "#!/bin/bash\ntrap 'echo got-term >> "+log+"; sleep 1; echo exited >> "+log+"; exit 0' TERM\necho started >> "+log+"\nwhile :; do sleep 0.1; done\n")

	stateDir := filepath.Join(dir, "state")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := buildHelperCommandBody(exe, "t-1", "t", dir, stateDir, time.Hour, nil, nil, child, nil, false, "")
	wrapper := write("wrapper.sh", "#!/bin/bash\n"+body)

	cmd := exec.Command("bash", wrapper)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "TMPDIR="+dir)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor := func(want string) {
		t.Helper()
		for i := 0; i < 100; i++ {
			if data, _ := os.ReadFile(log); strings.Contains(string(data), want) {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		data, _ := os.ReadFile(log)
		t.Fatalf("never saw %q; events:\n%s", want, data)
	}
	waitFor("started")
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()

	data, _ := os.ReadFile(log)
	got := string(data)
	for _, want := range []string{"got-term", "exited", "done _helper done --exit-code 130"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q; events:\n%s", want, got)
		}
	}
	if strings.Contains(got, "wrong-condatainer") {
		t.Errorf("the condatainer on PATH was called:\n%s", got)
	}
	if strings.Index(got, "exited") > strings.Index(got, "done _helper done") {
		t.Fatalf("done was recorded before the container exited:\n%s", got)
	}
}

// Only a scheduler's job may run again, so only its done event says that a signal stopped it. Every stop signal of the scheduler is one.
func TestHelperBodySaysASignalStoppedTheJob(t *testing.T) {
	body := func(kind *model.Kind) string {
		var sched model.Client
		if kind != nil {
			sched = kindOnly{kind: kind}
		}
		return buildHelperCommandBody("/opt/cnt/condatainer", "t-1", "t", "/w", "/w/state", time.Hour, nil, sched, "true", nil, false, "")
	}
	if strings.Contains(body(nil), "--stopped") {
		t.Error("a run with no job says it may run again")
	}
	lsf := body(scheduler.KindOf(model.SchedulerLSF))
	if strings.Count(lsf, "TERM INT USR2\n") != 3 || !strings.Contains(lsf, "done --exit-code 130 --stopped") {
		t.Errorf("an LSF helper:\n%s", lsf)
	}
}

// kindOnly is a scheduler of which only the Kind is asked.
type kindOnly struct {
	model.Client
	kind *model.Kind
}

func (k kindOnly) Kind() *model.Kind { return k.kind }

func TestHelperBodyRecordsTheNodeBeforeSettingUp(t *testing.T) {
	body := buildHelperCommandBody("/opt/cnt/condatainer", "t-1", "t", "/w", "/w/state", time.Hour, nil, nil, "true", nil, false, "")
	started, port := strings.Index(body, "\"$_cnt_bin\" _helper started\n"), strings.Index(body, "_helper pick-port")
	if started < 0 || started > port {
		t.Errorf("_helper started should come before _helper pick-port:\n%s", body)
	}
}

// A headless helper exports the resource variables of its spec, as a scheduler job script does.
func TestGenerateWrapperHeadlessExportsResources(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	spec := &model.ResourceSpec{Nodes: 1, Ranks: 1, RanksPerNode: 1, CpusPerRank: 4, MemPerNodeMB: 8192, Time: time.Hour}
	script := filepath.Join(t.TempDir(), "demo")
	if err := os.WriteFile(script, []byte("#!/bin/bash\necho hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	path, err := generateWrapper("demo-1", "demo", t.TempDir(), script, stateDir, "", "", nil, time.Hour, nil, spec, nil, "true", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"export NCPU=4\n", "export MEM=8192\n"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("job.sh lacks %q:\n%s", want, data)
		}
	}
	if strings.Contains(string(data), "OMP_NUM_THREADS") {
		t.Errorf("job.sh sets OMP_NUM_THREADS, which only a run sets:\n%s", data)
	}
}

// A flag nobody routed is one the job might silently drop.
func TestEveryRunFlagHasARoute(t *testing.T) {
	var out strings.Builder
	PrintRunFlags(&out, nil)
	printed := map[string]bool{}
	for _, m := range regexp.MustCompile(`--([a-z][a-z-]*)`).FindAllStringSubmatch(out.String(), -1) {
		printed[m[1]] = true
		if _, ok := RunFlagRoutes[m[1]]; !ok {
			t.Errorf("--%s has no entry in RunFlagRoutes: say where it takes effect", m[1])
		}
	}
	for name := range RunFlagRoutes {
		if !printed[name] {
			t.Errorf("RunFlagRoutes lists --%s, which helper run does not print", name)
		}
	}
}

func TestRunFlagDescriptionsStartInOneColumn(t *testing.T) {
	var out strings.Builder
	PrintRunFlags(&out, &model.ResourceSpec{CpusPerRank: 4, Time: 12 * time.Hour})
	row := regexp.MustCompile(`^(  (?:-\w, |    )--\S+(?: \S+)?   +)\S`)
	column := 0
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n")[1:] {
		m := row.FindStringSubmatch(line)
		if m == nil {
			t.Fatalf("not a flag line: %q", line)
		}
		if column == 0 {
			column = len(m[1])
		}
		if len(m[1]) != column || len(line) > 80 {
			t.Errorf("description starts in column %d, want %d, in at most 80 columns: %q", len(m[1]), column, line)
		}
	}
}

// A launch that ignores the project makes the job's exec ignore it too.
func TestRunPassesNoProjectToExec(t *testing.T) {
	script := filepath.Join(t.TempDir(), "demo")
	if err := os.WriteFile(script, []byte("#!/bin/bash\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, noProject := range []bool{false, true} {
		cmd, err := buildCondatainerCmd(RunOptions{ScriptPath: script, NoProject: noProject}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(cmd, " --no-project"); got != noProject {
			t.Errorf("NoProject=%v: command %q has --no-project = %v", noProject, cmd, got)
		}
	}
}

// A helper's exec names its launch kind, so the container gets the host-run relay a helper launch may have.
func TestRunNamesTheHelperLaunchToExec(t *testing.T) {
	script := filepath.Join(t.TempDir(), "demo")
	if err := os.WriteFile(script, []byte("#!/bin/bash\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd, err := buildCondatainerCmd(RunOptions{ScriptPath: script}, nil)
	if err != nil || !strings.Contains(cmd, " --launch-kind helper ") {
		t.Errorf("command = %q, %v; want --launch-kind helper", cmd, err)
	}
}

// A helper that asks for a GPU makes its exec load the GPU even with autoload_gpu off.
func TestRunPassesLoadGPUToExecWhenAGPUIsRequested(t *testing.T) {
	script := filepath.Join(t.TempDir(), "demo")
	if err := os.WriteFile(script, []byte("#!/bin/bash\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, count := range []int{0, 1} {
		spec := &model.ResourceSpec{Gpu: &model.GpuSpec{Count: count}}
		cmd, err := buildCondatainerCmd(RunOptions{ScriptPath: script}, spec)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(cmd, " --load-gpu"); got != (count > 0) {
			t.Errorf("GPU count %d: command %q has --load-gpu = %v", count, cmd, got)
		}
	}
}

// A run executes its own copy of the script, so later changes to the helper-scripts directory do not reach it.
func TestRunUsesACopyOfTheScript(t *testing.T) {
	script := filepath.Join(t.TempDir(), "demo")
	body := "#!/usr/bin/env bash\necho v1\n"
	if err := os.WriteFile(script, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd, err := buildCondatainerCmd(RunOptions{ScriptPath: script}, nil)
	if err != nil || !strings.HasSuffix(cmd, ` /usr/bin/env bash "$CNT_HELPER_STATE_DIR/script"`) {
		t.Errorf("command = %q, %v; want the interpreter, its argument and the copy", cmd, err)
	}

	stateDir := filepath.Join(t.TempDir(), "state")
	if _, err := generateWrapper("demo-1", "demo", t.TempDir(), script, stateDir, "", "", nil, time.Hour, nil, &model.ResourceSpec{}, nil, "true", nil, ""); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte("#!/bin/bash\necho v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(stateDir, copiedScriptName))
	if err != nil || string(got) != body {
		t.Errorf("copy = %q, %v; want the submitted bytes", got, err)
	}

	if err := os.WriteFile(script, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := generateWrapper("demo-2", "demo", t.TempDir(), script, filepath.Join(t.TempDir(), "s2"), "", "", nil, time.Hour, nil, &model.ResourceSpec{}, nil, "true", nil, ""); !errors.Is(err, notation.ErrShebang) {
		t.Errorf("a script with an unsupported interpreter line: %v", err)
	}
}

func TestNewHelperRunRecordsAccountAndPartitionOfSchedulerRuns(t *testing.T) {
	opts := RunOptions{Account: "lab", Partition: "gpu"}
	for _, runner := range []string{"SLURM", "PBS"} {
		run := newHelperRun("id", "code-server", "42", "/cwd", time.Hour, opts, nil, nil, nil, "pending", runner)
		if run.Account != "lab" || run.Partition != "gpu" {
			t.Errorf("%s run recorded %q/%q, want lab/gpu", runner, run.Account, run.Partition)
		}
	}
	run := newHelperRun("id", "code-server", "", "/cwd", time.Hour, opts, nil, nil, nil, "starting", "local")
	if run.Account != "" || run.Partition != "" {
		t.Errorf("a headless run recorded %q/%q, want none", run.Account, run.Partition)
	}
}

func TestNewHelperRunRecordsNoProject(t *testing.T) {
	for _, noProject := range []bool{true, false} {
		run := newHelperRun("id", "igv", "", "/cwd", time.Hour, RunOptions{NoProject: noProject}, nil, nil, nil, "starting", "local")
		if run.NoProject != noProject {
			t.Errorf("NoProject = %v, want %v", run.NoProject, noProject)
		}
	}
}

// The creates of the job carry the launch's --no-project, and the root is then found with no project read.
func TestNoProjectReachesCreateAndTheRootCheck(t *testing.T) {
	prep := Preparation{Base: "ubuntu24/base", Overlays: []string{"samtools/1.24"}}
	for noProject, want := range map[bool]string{true: "create --wait --no-submit --no-project ", false: "create --wait --no-submit "} {
		got := prep.steps("cnt", noProject)
		if len(got) != 2 || got[0].Line != "cnt "+want+"ubuntu24/base" || got[1].Line != "cnt "+want+"samtools/1.24" {
			t.Errorf("steps = %q", got)
		}
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "cnt-lock"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "cnt-lock", "lock.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	read := prepareRoot(context.Background(), root, false, &Preparation{})
	if read == nil {
		t.Fatal("a broken lock was not read")
	}
	if err := prepareRoot(context.Background(), root, true, &Preparation{}); err != nil && err.Error() == read.Error() {
		t.Errorf("--no-project read the project: %v", err)
	}
}

// A parameter, a directory and an overlay path reach the helper whole, whatever a shell would make of them.
func TestHelperJobScriptKeepsValuesWhole(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data(v2) & more")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := buildHelperCommandBody("/opt/cnt/condatainer", "t-1", "t", dir, dir, time.Hour,
		map[string]string{"QUERY": "a;touch ran", "PICK": "x>y"}, nil, "true", nil, false, "")
	var lines []string
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "export QUERY=") || strings.HasPrefix(line, "export PICK=") ||
			strings.HasPrefix(line, "export CNT_HELPER_CWD=") || strings.HasPrefix(line, "cd ") {
			lines = append(lines, line)
		}
	}
	lines = append(lines, `printf '%s\n' "$QUERY" "$PICK" "$CNT_HELPER_CWD" "$PWD"`)
	cmd := exec.Command("bash", "-ec", strings.Join(lines, "\n"))
	cmd.Dir = t.TempDir()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if want := "a;touch ran\nx>y\n" + dir + "\n" + dir + "\n"; string(out) != want {
		t.Errorf("the script read %q, want %q", out, want)
	}

	script := filepath.Join(dir, "helper.sh")
	if err := os.WriteFile(script, []byte("#!/bin/bash\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(dir, "a;b.sqf")
	command, err := buildCondatainerCmd(RunOptions{ScriptPath: script, Overlays: []string{overlay}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := "-o " + utils.ShellQuote(overlay); !strings.Contains(command, want) {
		t.Errorf("command lacks %s:\n%s", want, command)
	}
}

func TestNewHelperIDCreatesTheStateFiles(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir()) // no helper directory yet, as on a first run
	first, second := newHelperID("code-server"), newHelperID("code-server")
	if first == second {
		t.Fatalf("two runs share the id %q", first)
	}
	for _, id := range []string{first, second} {
		for _, path := range []string{EventsFilePath(id), JobLogFilePath(id)} {
			info, err := os.Stat(path)
			if err != nil || info.Size() != 0 {
				t.Errorf("%s: want an empty file, got %v, %v", path, info, err)
			}
		}
		for path, want := range map[string]os.FileMode{StateDir(id): 0o700, EventsFilePath(id): 0o600} {
			if info, err := os.Stat(path); err != nil || info.Mode().Perm() != want {
				t.Errorf("%s: want mode %o, got %v, %v", path, want, info, err)
			}
		}
	}
}

func TestAppendEventCreatesAPrivateFile(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if err := os.MkdirAll(StateDir("svc-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := AppendEvent("svc-1", StateEvent{Type: "ready", URLPath: "?token=x"}); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(EventsFilePath("svc-1")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("events: want mode 600, got %v, %v", info, err)
	}
}

// The job restores pins it names after --, so a key is never read as a flag, and before it creates the other overlays one by one, saying which.
func TestPreparationStepsInOrderAndNamed(t *testing.T) {
	prep := Preparation{Root: "/proj", Pins: []string{"star/2.7.11b", "path:data/g.sqf", "-odd"}, Overlays: []string{"jq", "fd"}}
	got := prep.steps("cnt", false)
	want := []JobStep{
		{"Restoring `star/2.7.11b`, `path:data/g.sqf`, `-odd`", "cnt project restore --project /proj --wait --no-submit -- star/2.7.11b path:data/g.sqf -odd"},
		{"Installing `jq` (1 of 2)", "cnt create --wait --no-submit jq"},
		{"Installing `fd` (2 of 2)", "cnt create --wait --no-submit fd"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("steps = %q, want %q", got, want)
	}
}

// A data overlay, a job build and a build that asks are not for the job to install.
func TestJobBlock(t *testing.T) {
	for name, tc := range map[string]struct {
		kind        artifact.Type
		inJob, asks bool
		blocked     bool
	}{
		"app":           {kind: artifact.TypeApp},
		"os":            {kind: artifact.TypeOS},
		"data":          {kind: artifact.TypeData, blocked: true},
		"a job build":   {kind: artifact.TypeApp, inJob: true, blocked: true},
		"one that asks": {kind: artifact.TypeApp, asks: true, blocked: true},
	} {
		if why := jobBlock(tc.kind, tc.inJob, tc.asks); (why != "") != tc.blocked {
			t.Errorf("%s: %q", name, why)
		}
	}
}

// The job script leaves the tmp parent a directory of the user's with mode 0700, and stops on a link.
func TestJobScriptMakesTheTmpParentPrivate(t *testing.T) {
	run := func(parent string) (string, error) {
		bash := exec.Command("bash", "-c", privateParentScript(utils.ShellWord(parent))+`printf %s "$_cnt_tmp_parent"`)
		out, err := bash.CombinedOutput()
		return string(out), err
	}
	base := t.TempDir()

	missing := filepath.Join(base, "missing")
	existing := filepath.Join(base, "existing")
	if err := os.Mkdir(existing, 0o775); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(existing, 0o775); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{missing, existing} {
		if out, err := run(dir); err != nil || out != dir {
			t.Fatalf("run(%s) = %q, %v", dir, out, err)
		}
		if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
			t.Errorf("%s mode = %v, %v, want 0700", dir, info, err)
		}
	}

	link := filepath.Join(base, "link")
	if err := os.Symlink(existing, link); err != nil {
		t.Fatal(err)
	}
	if out, err := run(link); err == nil {
		t.Errorf("a link was accepted: %q", out)
	}
}

// The job's tmp dir is <node-local dir>/cnt-$USER/<id>, and the cnt-$USER level is 0700 whatever the node-local dir is.
func TestJobScriptTmpDirIsUnderAPrivateLevel(t *testing.T) {
	body := buildHelperCommandBody("/opt/cnt/condatainer", "run-1", "x", "/", "/state", time.Hour, nil, cancelScheduler{}, "true", nil, false, "")
	setup := body[:strings.Index(body, `mkdir -p "$CNT_HELPER_TMPDIR"`)]
	nodeLocal := t.TempDir()
	if err := os.Chmod(nodeLocal, 0o777); err != nil {
		t.Fatal(err)
	}
	bash := exec.Command("bash", "-c", setup+`printf %s "$CNT_HELPER_TMPDIR"`)
	bash.Env = []string{"PATH=" + os.Getenv("PATH"), "USER=alice", "SLURM_TMPDIR=" + nodeLocal, "SLURM_JOB_ID=1"}
	out, err := bash.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	want := filepath.Join(nodeLocal, "cnt-alice", "run-1")
	if string(out) != want {
		t.Errorf("CNT_HELPER_TMPDIR = %q, want %q", out, want)
	}
	if info, err := os.Stat(filepath.Dir(want)); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("cnt-alice mode = %v, %v, want 0700", info, err)
	}
}

func TestShellSettingsAreBetweenTheHelperAndTheFlags(t *testing.T) {
	shell := model.ShellSettings{Partition: "big", Account: "shell", JobName: "other", Resources: model.ResourceSpec{Time: time.Hour, MemPerNodeMB: 2048}}
	spec := resolveSpec(jobrequest.Resources{}, shell, &model.ResourceSpec{Time: 2 * time.Hour})
	if spec.Time != 2*time.Hour || spec.MemPerNodeMB != 2048 {
		t.Errorf("spec = %+v, want the flag's time and the shell's memory", spec)
	}
	c := buildHelperScriptSpecs("demo", "/w", "mine", "", shell, nil, spec).Control
	if c.Account != "mine" || c.Partition != "big" || c.JobName != "cnt-h-demo" {
		t.Errorf("control = %+v", c)
	}
	base := resolveSpec(jobrequest.Resources{}, model.ShellSettings{}, nil).Time
	if got := resolveSpec(jobrequest.Resources{}, model.ShellSettings{NoTimeLimit: true}, nil).Time; got != base {
		t.Errorf("time = %v with no limit in the shell, want the helper's %v", got, base)
	}
}
