package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/build"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/report"
	"github.com/condatainer/condatainer/internal/utils"
)

// Each planned step becomes the action it is: an installed overlay is adopted,
// a pull fetches with its copy's keys, and a build says where it runs.
func TestReportStepNamesTheAction(t *testing.T) {
	identity := meta.KeyRef{Scheme: "definition-identity-v1", SHA256: "9f2c"}
	installed := filepath.Join(t.TempDir(), "tool--1.sqf")
	if err := os.WriteFile(installed, []byte("sqf"), 0o644); err != nil {
		t.Fatal(err)
	}

	adopt := reportStep(build.PlannedStep{Name: "tool/1", Installed: true, Path: installed})
	if adopt.Action != report.ActionAdopt || adopt.Size != 3 || adopt.Format != report.FormatSquashFS {
		t.Errorf("adopt = %+v", adopt)
	}

	fetch := reportStep(build.PlannedStep{Name: "os/1", Pull: true, Endpoint: "ghcr.io/lab/cnt",
		Digest: "sha256:abcd", Identity: identity, Path: "/images/os--1.sqf"})
	if fetch.Action != report.ActionFetch || fetch.Endpoint != "ghcr.io/lab/cnt" || fetch.Digest != "sha256:abcd" ||
		fetch.Identity != identity || fetch.Runs != "" || fetch.Size != 0 {
		t.Errorf("fetch = %+v", fetch)
	}

	local := reportStep(build.PlannedStep{Name: "app/1", Path: "/images/app--1.sqf"})
	job := reportStep(build.PlannedStep{Name: "data/1", InJob: true, Path: "/images/data--1.sqf"})
	if local.Action != report.ActionBuild || local.Runs != report.RunsLocal || job.Runs != report.RunsJob {
		t.Errorf("local = %+v, job = %+v", local, job)
	}
}

// A step's dependencies keep their role, and an installed one its location.
func TestReportStepCarriesItsDependencies(t *testing.T) {
	step := reportStep(build.PlannedStep{Name: "grch38/salmon/1.10.2/gencode47-k31", Deps: []build.PlannedDep{
		{Name: "salmon/1.10.2", Type: "app", Role: meta.RoleApp},
		{Name: "grch38/transcript/gencode/47", Type: "data", Role: meta.RoleData, Installed: true, Path: "/images/t.sqf"},
	}})
	if len(step.Deps) != 2 {
		t.Fatalf("deps = %+v", step.Deps)
	}
	if d := step.Deps[0]; d.Name != "salmon/1.10.2" || d.Role != meta.RoleApp || d.Installed || d.Path != "" {
		t.Errorf("app dep = %+v", d)
	}
	if d := step.Deps[1]; d.Role != meta.RoleData || !d.Installed || d.Path != "/images/t.sqf" || d.Format != report.FormatSquashFS {
		t.Errorf("installed data dep = %+v", d)
	}
}

func planOf(t *testing.T, steps []build.PlannedStep, pc planContext) string {
	t.Helper()
	var out strings.Builder
	writePlan(&out, steps, pc, false)
	return out.String()
}

func TestPlanLinesNameWhatIsDoneToEachOverlay(t *testing.T) {
	dir := t.TempDir()
	at := func(name string) string { return filepath.Join(dir, name+".sqf") }
	steps := []build.PlannedStep{
		{Name: "samtools/1.22.1", Path: at("samtools--1.22.1")},
		{Name: "samtools/1.25", Path: at("samtools--1.25")},
		{Name: "bwa/0.7.19", Path: at("bwa--0.7.19"), Pull: true, Endpoint: "ghcr.io/condatainer/apps"},
		{Name: "grch38/genome/gencode", Path: at("grch38--genome--gencode"), InJob: true, DependsOn: []string{"samtools/1.25"}},
		{Name: "cellranger/9.0.1", Path: at("cellranger--9.0.1"), RequiresInput: true},
	}
	typed := map[string]string{
		"samtools/1.22.1":       "samtools/1.22",
		"bwa/0.7.19":            "bwa/0.7.19",
		"grch38/genome/gencode": "grch38/genome/gencode",
		"cellranger/9.0.1":      "cellranger/9.0.1",
	}
	got := planOf(t, steps, planContext{typed: typed, dir: dir})
	for _, want := range []string{
		"Plan: 5 overlays into " + dir,
		"samtools/1.22.1         build locally    typed samtools/1.22\n",
		"samtools/1.25           build locally    for grch38/genome/gencode\n",
		"bwa/0.7.19              pull from ghcr.io\n",
		"grch38/genome/gencode   build by job\n",
		"cellranger/9.0.1        build locally    requires input\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("plan lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "ghcr.io/") {
		t.Errorf("the pull shows more than the registry host:\n%s", got)
	}
}

func TestPlanLinesAnInstalledNameIsALineAboveTheBlock(t *testing.T) {
	dir := t.TempDir()
	steps := []build.PlannedStep{
		{Name: "bwa/0.7.19", Path: filepath.Join(dir, "bwa--0.7.19.sqf"), Installed: true},
		{Name: "samtools/1.22.1", Path: filepath.Join(dir, "samtools--1.22.1.sqf")},
	}
	got := planOf(t, steps, planContext{typed: map[string]string{"bwa/0.7.19": "bwa/0.7.19", "samtools/1.22.1": "samtools/1.22.1"}, dir: dir})
	if !strings.HasPrefix(got, "bwa/0.7.19 is already installed\n\nPlan: 1 overlay into ") {
		t.Errorf("installed line and block:\n%s", got)
	}
	if strings.Count(got, "bwa/0.7.19") != 1 {
		t.Errorf("an installed overlay has a row:\n%s", got)
	}

	allInstalled := planOf(t, steps[:1], planContext{dir: dir})
	if allInstalled != "bwa/0.7.19 is already installed\n" {
		t.Errorf("nothing to build still prints a block:\n%s", allInstalled)
	}
}

func TestPlanLinesShowAFileOutsideTheImagesDirByItsPath(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	here := filepath.Join(wd, "ref.sqf")
	under := filepath.Join(wd, "out", "refenv.sqf")
	steps := []build.PlannedStep{
		{Name: "ref", Path: here},
		{Name: "mine/1", Path: under},
	}
	got := planOf(t, steps, planContext{})
	for _, want := range []string{
		"Plan: 2 overlays\n",
		"  ./ref.sqf",
		"  out/refenv.sqf   build locally    named mine/1\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("plan lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, " into ") {
		t.Errorf("a plan of paths names an images directory:\n%s", got)
	}
}

func TestPlanLinesRebuildAnInstalledFileUnderUpdate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bwa--0.7.19.sqf")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	steps := []build.PlannedStep{{Name: "bwa/0.7.19", Path: path, InJob: true}}
	got := planOf(t, steps, planContext{dir: dir, update: true})
	if !strings.Contains(got, "rebuild by job") {
		t.Errorf("update plan:\n%s", got)
	}
}

func TestForNoteNamesTheFirstDependent(t *testing.T) {
	for _, tc := range []struct {
		dependents []string
		want       string
	}{
		{[]string{"a"}, "for a"},
		{[]string{"a", "b"}, "for a +1 more"},
		{[]string{"a", "b", "c", "d"}, "for a +3 more"},
	} {
		if got := forNote(tc.dependents); got != tc.want {
			t.Errorf("forNote(%v) = %q, want %q", tc.dependents, got, tc.want)
		}
	}
}

func TestPlanLinesAnOverlayTheUserTypedHasNoForNote(t *testing.T) {
	dir := t.TempDir()
	steps := []build.PlannedStep{
		{Name: "samtools/1.25", Path: filepath.Join(dir, "a.sqf")},
		{Name: "grch38/genome/gencode", Path: filepath.Join(dir, "b.sqf"), DependsOn: []string{"samtools/1.25"}},
	}
	typed := map[string]string{"samtools/1.25": "samtools/1.25", "grch38/genome/gencode": "grch38/genome/gencode"}
	if got := planOf(t, steps, planContext{typed: typed, dir: dir}); strings.Contains(got, " for ") {
		t.Errorf("a typed name carries a for note:\n%s", got)
	}
}

func TestPrintPlanIsHiddenByQuiet(t *testing.T) {
	was := utils.QuietMode
	utils.QuietMode = true
	defer func() { utils.QuietMode = was }()
	var out strings.Builder
	printPlan(&out, []build.PlannedStep{{Name: "bwa/0.7.19", Path: "/x/bwa.sqf"}}, true)
	if out.Len() != 0 {
		t.Errorf("-q printed %q", out.String())
	}
}

func TestWritePlanEndsADryRunWithItsLine(t *testing.T) {
	var out strings.Builder
	writePlan(&out, nil, planContext{}, true)
	if out.String() != "Dry run: nothing was built, pulled or submitted.\n" {
		t.Errorf("dry run of nothing: %q", out.String())
	}
}

func TestInstalledLineSaysWhatWasTypedTheLayerAndWhatIsNewer(t *testing.T) {
	inRoot := func(file string) string { return filepath.Join(os.Getenv("CNT_ROOT"), "images", file) }
	dir := t.TempDir()
	pc := planContext{
		typed: map[string]string{"code-server/4.100.0": "code-server", "bwa/0.7.19": "bwa/0.7.19"},
		newer: map[string]string{"code-server/4.100.0": "4.146.0"},
	}
	for _, tc := range []struct{ name, path, want string }{
		{"code-server/4.100.0", inRoot("code-server--4.100.0.sqf"), "code-server is already installed as code-server/4.100.0 (cnt-root layer, newer: 4.146.0)"},
		{"bwa/0.7.19", inRoot("bwa--0.7.19.sqf"), "bwa/0.7.19 is already installed (cnt-root layer)"},
		{"other/1.0", "", "other/1.0 is already installed"},
		{"tool", filepath.Join(dir, "tool.sqf"), filepath.Join(dir, "tool.sqf") + " already exists"},
	} {
		if got := installedLine(build.PlannedStep{Name: tc.name, Path: tc.path}, pc); got != tc.want {
			t.Errorf("installedLine(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestPlanLinesReportAnInstalledNameWithANewerVersion(t *testing.T) {
	steps := []build.PlannedStep{{Name: "code-server/4.100.0", Path: "/images/c.sqf", Installed: true}}
	_, _, newer := planLines(steps, planContext{newer: map[string]string{"code-server/4.100.0": "4.146.0"}})
	if !newer {
		t.Error("the newer version is not reported")
	}
	if _, _, newer := planLines(steps, planContext{}); newer {
		t.Error("a newer version is reported with none on offer")
	}
}

// The hint about a newer version waits for a local build, and is not held for a dry run, a job or a plan with nothing to build.
func TestWritePlanTimesTheNewerHint(t *testing.T) {
	dir := t.TempDir()
	installed := build.PlannedStep{Name: "code-server/4.100.0", Path: filepath.Join(dir, "c.sqf"), Installed: true}
	local := build.PlannedStep{Name: "bwa/0.7.19", Path: filepath.Join(dir, "b.sqf")}
	job := build.PlannedStep{Name: "bwa/0.7.19", Path: filepath.Join(dir, "b.sqf"), InJob: true}
	pc := planContext{dir: dir, newer: map[string]string{"code-server/4.100.0": "4.146.0"}}
	for name, tc := range map[string]struct {
		steps   []build.PlannedStep
		dryRun  bool
		pending bool
	}{
		"nothing to build": {[]build.PlannedStep{installed}, false, false},
		"dry run":          {[]build.PlannedStep{installed, local}, true, false},
		"a job":            {[]build.PlannedStep{installed, job}, false, false},
		"a local build":    {[]build.PlannedStep{installed, local}, false, true},
	} {
		newerPending = false
		var out strings.Builder
		writePlan(&out, tc.steps, pc, tc.dryRun)
		if newerPending != tc.pending {
			t.Errorf("%s: hint pending = %v, want %v", name, newerPending, tc.pending)
		}
	}
	newerPending = false
}

// One layer is named in the header. Several are counted there, and each row names its own.
func TestPlanLinesNameTheLayers(t *testing.T) {
	prev := config.GlobalDataPaths
	t.Cleanup(func() { config.GlobalDataPaths = prev })
	shared, other := filepath.Join(os.Getenv("CNT_ROOT"), "images"), t.TempDir()
	config.GlobalDataPaths.ImagesDirs = []string{other, shared}
	a := build.PlannedStep{Name: "a/1", Path: filepath.Join(shared, "a--1.sqf"), InJob: true}
	b := build.PlannedStep{Name: "b/1", Path: filepath.Join(other, "b--1.sqf")}
	file := build.PlannedStep{Name: "c", Path: "/elsewhere/c.sqf"}
	for _, tc := range []struct {
		steps []build.PlannedStep
		want  string
	}{
		{[]build.PlannedStep{a, file}, "Plan: 2 overlays into the cnt-root layer\n  a/1                build by job\n  /elsewhere/c.sqf   build locally\n"},
		{[]build.PlannedStep{a, b, file}, "Plan: 3 overlays into 2 layers\n" +
			"  a/1                build by job    cnt-root layer\n" +
			"  b/1                build locally   " + other + "\n" +
			"  /elsewhere/c.sqf   build locally\n"},
	} {
		if got := planOf(t, tc.steps, planContext{dir: shared}); got != tc.want {
			t.Errorf("plan =\n%s\nwant\n%s", got, tc.want)
		}
	}
}
