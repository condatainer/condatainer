package cmd

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/helper"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/runtime/mount"
	"github.com/condatainer/condatainer/internal/settings/settingstest"
	"github.com/condatainer/condatainer/internal/utils"
)

func TestParsePostScriptHelperFlags(t *testing.T) {
	flags, rest, err := parsePostScriptHelperFlags([]string{
		"-m", "16g",
		"--cpu=6",
		"-t12h",
		"--gpu", "a100:1",
		"-eenv.img",
		"-o", "one.sqfs",
		"--overlay=two.sqfs",
		"-w", "work/dir",
		"--rerun", "2",
		"-y",
	})
	if err != nil {
		t.Fatalf("parsePostScriptHelperFlags returned error: %v", err)
	}
	if !flags.memSet || flags.mem != "16g" {
		t.Fatalf("mem flag = (%v, %q), want (true, 16g)", flags.memSet, flags.mem)
	}
	if !flags.cpusSet || flags.cpus != 6 {
		t.Fatalf("cpus flag = (%v, %d), want (true, 6)", flags.cpusSet, flags.cpus)
	}
	if !flags.timeSet || flags.time != "12h" {
		t.Fatalf("time flag = (%v, %q), want (true, 12h)", flags.timeSet, flags.time)
	}
	if !flags.gpuSet || flags.gpu != "a100:1" {
		t.Fatalf("gpu flag = (%v, %q), want (true, a100:1)", flags.gpuSet, flags.gpu)
	}
	if !flags.envSet || flags.env != "env.img" {
		t.Fatalf("env flag = (%v, %q), want (true, env.img)", flags.envSet, flags.env)
	}
	if !flags.cwdSet || flags.cwd != "work/dir" {
		t.Fatalf("cwd flag = (%v, %q), want (true, work/dir)", flags.cwdSet, flags.cwd)
	}
	if !flags.rerunSet || flags.rerun != "2" || !flags.yesSet {
		t.Fatalf("rerun, yes = (%v, %q), %v; want (true, 2), true", flags.rerunSet, flags.rerun, flags.yesSet)
	}
	if len(flags.overlays) != 2 || flags.overlays[0] != "one.sqfs" || flags.overlays[1] != "two.sqfs" {
		t.Fatalf("overlays = %#v, want [one.sqfs two.sqfs]", flags.overlays)
	}
	if len(rest) != 0 {
		t.Fatalf("rest = %#v, want none", rest)
	}
}

func TestParsePostScriptHelperFlagsAccountAndPartition(t *testing.T) {
	flags, rest, err := parsePostScriptHelperFlags([]string{
		"-Amyproj",
		"--partition", "gpu",
	})
	if err != nil {
		t.Fatalf("parsePostScriptHelperFlags returned error: %v", err)
	}
	if !flags.accountSet || flags.account != "myproj" {
		t.Fatalf("account flag = (%v, %q), want (true, myproj)", flags.accountSet, flags.account)
	}
	if !flags.partitionSet || flags.partition != "gpu" {
		t.Fatalf("partition flag = (%v, %q), want (true, gpu)", flags.partitionSet, flags.partition)
	}
	if len(rest) != 0 {
		t.Fatalf("rest = %#v, want none", rest)
	}

	flags, rest, err = parsePostScriptHelperFlags([]string{"-p", "gpu"})
	if err != nil {
		t.Fatalf("parsePostScriptHelperFlags returned error: %v", err)
	}
	if !flags.partitionSet || flags.partition != "gpu" {
		t.Fatalf("-p partition flag = (%v, %q), want (true, gpu)", flags.partitionSet, flags.partition)
	}
	if len(rest) != 0 {
		t.Fatalf("rest = %#v, want none", rest)
	}
}

func TestParsePostScriptHelperFlagsPassesThroughAfterDoubleDash(t *testing.T) {
	_, rest, err := parsePostScriptHelperFlags([]string{"-m", "16g", "--", "--mem", "helper-value"})
	if err != nil {
		t.Fatalf("parsePostScriptHelperFlags returned error: %v", err)
	}
	if len(rest) != 3 || rest[0] != "--" || rest[1] != "--mem" || rest[2] != "helper-value" {
		t.Fatalf("rest = %#v, want [-- --mem helper-value]", rest)
	}
}

func TestParsePostScriptHelperFlagsRequiresValues(t *testing.T) {
	if _, _, err := parsePostScriptHelperFlags([]string{"-m"}); err == nil {
		t.Fatal("expected missing -m value to return an error")
	}
	if _, _, err := parsePostScriptHelperFlags([]string{"--cpu=0"}); err == nil {
		t.Fatal("expected invalid --cpu value to return an error")
	}
}

func TestParsePostScriptHelperFlagsWait(t *testing.T) {
	flags, rest, err := parsePostScriptHelperFlags([]string{"--wait", "--mem", "8g"})
	if err != nil || !flags.waitSet || len(rest) != 0 {
		t.Fatalf("--wait: flags.waitSet=%v rest=%#v err=%v", flags.waitSet, rest, err)
	}
	if _, _, err := parsePostScriptHelperFlags([]string{"--wait=1"}); err == nil {
		t.Fatal("--wait=1 should be rejected: the flag takes no value")
	}
}

func TestParsePostScriptHelperFlagsExcludeNodes(t *testing.T) {
	flags, _, err := parsePostScriptHelperFlags([]string{"--exclude-nodes", "a, b.example"})
	if err != nil {
		t.Fatal(err)
	}
	if !flags.excludeSet || len(flags.exclude) != 2 || flags.exclude[0] != "a" || flags.exclude[1] != "b.example" {
		t.Fatalf("exclude flag = (%v, %#v), want (true, [a b.example])", flags.excludeSet, flags.exclude)
	}
	flags, _, err = parsePostScriptHelperFlags([]string{"--exclude-nodes="})
	if err != nil {
		t.Fatal(err)
	}
	if !flags.excludeSet || flags.exclude == nil || len(flags.exclude) != 0 {
		t.Fatalf("empty exclude flag = (%v, %#v), want (true, empty non-nil)", flags.excludeSet, flags.exclude)
	}
	if _, _, err := parsePostScriptHelperFlags([]string{"--exclude-nodes", "a;b"}); err == nil {
		t.Fatal("a name with shell syntax should be refused")
	}
}

func TestParsePostScriptHelperFlagsEnvOverlay(t *testing.T) {
	flags, rest, err := parsePostScriptHelperFlags([]string{"--env-overlay", "env.img", "--env=x.img"})
	if err != nil {
		t.Fatal(err)
	}
	if !flags.envSet || flags.env != "env.img" {
		t.Errorf("--env-overlay = (%v, %q), want (true, env.img)", flags.envSet, flags.env)
	}
	if len(rest) != 1 || rest[0] != "--env=x.img" {
		t.Errorf("--env is not a helper flag and stays with the script: %#v", rest)
	}
}

func TestAskToStart(t *testing.T) {
	old := utils.YesMode
	defer func() { utils.YesMode = old }()

	utils.YesMode = true
	if ok, err := askToStart(t.Context()); !ok || err != nil {
		t.Errorf("with -y: %v, %v; want to start", ok, err)
	}
	// A test has no terminal, so without -y there is nobody to ask.
	utils.YesMode = false
	if ok, err := askToStart(t.Context()); ok || err == nil || !strings.Contains(err.Error(), "-y") {
		t.Errorf("without a terminal: %v, %v; want a refusal that names -y", ok, err)
	}
}

// A flag beside --rerun wins over the run's value, and the rest of the run stays.
func TestApplyRunFlagsWinOverARerun(t *testing.T) {
	script := filepath.Join(t.TempDir(), "demo")
	text := "#!/bin/bash\n#PARAM: auth values=github,microsoft desc=login\n#SLOT: r choices=r/4.4,r/4.5 desc=R\n#SLOT: py default=python/3.12 desc=Python\n"
	if err := os.WriteFile(script, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	opts := helper.RunOptions{ScriptPath: script}
	helper.ApplyHistoryRun(&opts, &helper.HelperRun{
		CWD: "/old", CPU: 2, Mem: "8G", WalltimeSecs: 7200, Account: "lab",
		Params: map[string]string{"auth": "github"}, Slots: map[string]string{"r": "r/4.4", "py": "python/3.12"},
	})
	flags, _, err := parsePostScriptHelperFlags([]string{"-t", "4", "--slot", "r=r/4.5", "--param", "auth=microsoft", "-o", "igv/2"})
	if err != nil {
		t.Fatal(err)
	}
	overrides, err := resourceOverrides(flags)
	if err != nil {
		t.Fatal(err)
	}
	applyRunFlags(&opts, flags, overrides, "", map[string]string{"auth": "microsoft"})

	if opts.Resources.Time != 4*time.Hour || opts.Resources.CpusPerTask != 2 || opts.Resources.GetMemPerNodeMB() != 8*1024 {
		t.Errorf("Resources = %+v, want the flag's 4h over the run's 2 CPUs and 8G", opts.Resources)
	}
	if opts.Params["auth"] != "microsoft" || opts.Account != "lab" || opts.CWD != "/old" {
		t.Errorf("Params, Account, CWD = %v, %q, %q; want auth=microsoft, lab, /old", opts.Params, opts.Account, opts.CWD)
	}
	if want := []string{"py=python/3.12", "r=r/4.5"}; !slices.Equal(opts.Slots, want) {
		t.Errorf("Slots = %v, want %v", opts.Slots, want)
	}
	if !slices.Equal(opts.Overlays, []string{"igv/2"}) {
		t.Errorf("Overlays = %v, want the flag's", opts.Overlays)
	}
}

func TestApplyRunFlagsEnvDashClearsTheEnv(t *testing.T) {
	opts := helper.RunOptions{EnvImg: "env.img"}
	flags, _, _ := parsePostScriptHelperFlags([]string{"-e", "-"})
	applyRunFlags(&opts, flags, nil, "", nil)
	if opts.EnvImg != "" {
		t.Errorf("EnvImg = %q, want none", opts.EnvImg)
	}
}

// --no-submit is taken after the helper's name, as the other run flags are.
func TestApplyRunFlagsNoSubmit(t *testing.T) {
	settingstest.ClearFlags(t)
	flags, rest, err := parsePostScriptHelperFlags([]string{"--no-submit", "--cpu", "2"})
	if err != nil || len(rest) != 0 {
		t.Fatalf("rest = %v, err = %v", rest, err)
	}
	var opts helper.RunOptions
	applyRunFlags(&opts, flags, nil, "", nil)
	if !opts.NoSubmit {
		t.Error("NoSubmit is not set")
	}
	if _, _, err := parsePostScriptHelperFlags([]string{"--no-submit=1"}); err == nil {
		t.Error("--no-submit=1 is accepted")
	}
}

func TestMissingValuesLinesSplitByKind(t *testing.T) {
	m := &helper.ErrMissingValues{
		Params: []helperscript.Param{{Name: "auth"}, {Name: "theme"}},
		Slots:  []mount.Decl{{Name: "r"}},
	}
	if got, want := strings.Join(missingValuesLines(m), "\n"), "slot r missing\nparameters auth, theme missing"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// A missing env beside missing values is a second error on its own line.
func TestHelperRunRefusalPrintsMissingValuesAndTheEnvAsTwoErrors(t *testing.T) {
	env := &helper.ErrEnvMissing{Path: "/work/env.img", Packages: helper.PackageStatuses([]helperscript.Package{{Name: "r-base"}}, nil)}
	plan := &helper.RunPlan{Options: helper.RunOptions{ScriptName: "rstudio-server", CWD: "/work"}}

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = w
	got := helperRunRefusal(plan, &helper.ErrMissingValues{Slots: []mount.Decl{{Name: "r"}}, Env: env}, 0)
	os.Stderr = stderr
	w.Close()
	printed, _ := io.ReadAll(r)

	if !strings.Contains(string(printed), "slot r missing") || strings.Contains(string(printed), "environment overlay") {
		t.Errorf("printed %q, want only the missing slot", printed)
	}
	if want := "rstudio-server needs a writable environment overlay, and ./env.img is not found\n  packages: r-base"; got == nil || got.Error() != want {
		t.Errorf("returned %v, want %q", got, want)
	}
}

// The env refusals name what is missing and each package, and never a command.
func TestEnvRefusalMessages(t *testing.T) {
	pkgs := []helperscript.Package{{Name: "r-base", Min: "4.4", Max: "4.5"}, {Name: "jupyterlab", Min: "3"}}
	cwd := "/work"

	none := &helper.ErrEnvMissing{Path: "/work/env.img", Packages: helper.PackageStatuses(pkgs, nil)}
	want := "rstudio-server needs a writable environment overlay, and ./env.img is not found\n" +
		"  packages: r-base min=4.4 max=4.5\n" +
		"            jupyterlab min=3"
	if got := envMissingMessage("rstudio-server", cwd, none); got != want {
		t.Errorf("nothing found:\n%s\nwant:\n%s", got, want)
	}

	snapshot := &helper.ErrEnvMissing{Path: "/work/env.img", Snapshot: "/work/env.sqf", Packages: helper.PackageStatuses(pkgs, map[string]string{"r-base": "4.4.3"})}
	want = "rstudio-server needs a writable environment overlay\n" +
		"  found:    ./env.sqf, read-only\n" +
		"  missing:  ./env.img, the writable layer on top of env.sqf\n" +
		"  packages: r-base min=4.4 max=4.5   4.4.3\n" +
		"            jupyterlab min=3         not installed"
	if got := envMissingMessage("rstudio-server", cwd, snapshot); got != want {
		t.Errorf("snapshot only:\n%s\nwant:\n%s", got, want)
	}

	pkgs = append(pkgs, helperscript.Package{Name: "python"})
	lacking := &helper.ErrMissingPackages{EnvImg: "/work/env.img", Statuses: helper.PackageStatuses(pkgs, map[string]string{"r-base": "4.3.1", "python": "3.12.2"})}
	want = "environment overlay ./env.img lacks packages rstudio-server needs\n" +
		"  r-base min=4.4 max=4.5   4.3.1, outside the range\n" +
		"  jupyterlab min=3         not installed\n" +
		"  python                   3.12.2"
	if got := lackingMessage("rstudio-server", cwd, lacking); got != want {
		t.Errorf("lacking:\n%s\nwant:\n%s", got, want)
	}
	for _, msg := range []string{envMissingMessage("x", cwd, none), envMissingMessage("x", cwd, snapshot), lackingMessage("x", cwd, lacking)} {
		if strings.Contains(msg, "condatainer ") {
			t.Errorf("a refusal prints a command: %s", msg)
		}
	}
}
