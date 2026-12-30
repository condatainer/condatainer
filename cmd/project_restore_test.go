package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/project/restore"
	"github.com/condatainer/condatainer/internal/report"
	"github.com/spf13/pflag"
)

// --dry-run reports the plan and acquires nothing. The project below has no
// images at all, so every step is work and none of it may happen.
func TestProjectRestoreDryRunAcquiresNothing(t *testing.T) {
	root := newProject(t)
	writeScript(t, root, "run.sh", "#DEP: star/2.7.11b\nrun\n")
	relative := vendorArtifact(t, root, "star/2.7.11b", "echo star\n")
	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(relative)
	if err := lock.Publish(root, l); err != nil {
		t.Fatal(err)
	}

	before := lockBytes(t, root)
	if out, err := run(t, "project", "restore", "--dry-run", "--no-prebuilt"); err != nil {
		t.Fatalf("dry run failed: %v\n%s", err, out)
	}
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(entry.Name(), ".sqf") {
			t.Errorf("a dry run produced %s", path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if after := lockBytes(t, root); after != before {
		t.Error("a dry run rewrote the lock")
	}
}

// The plan names the layer -l chooses.
func TestProjectRestoreInstallsIntoTheLayerNamed(t *testing.T) {
	root := newProject(t)
	writeScript(t, root, "run.sh", "#DEP: star/2.7.11b\nrun\n")
	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(vendorArtifact(t, root, "star/2.7.11b", "echo star\n"))
	if err := lock.Publish(root, l); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{}, {"-l", "user"}} {
		layer := config.LayerCntRoot
		if len(args) > 0 {
			layer = config.LayerUser
		}
		dir, err := config.GetWritableImagesDirIn(layer)
		if err != nil {
			t.Fatal(err)
		}
		out, err := run(t, append([]string{"project", "restore", "--dry-run", "--no-prebuilt"}, args...)...)
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		if want := "To install: 1" + intoLayer(dir); !strings.Contains(out, want) {
			t.Errorf("%v: no %q in\n%s", args, want, out)
		}
	}
}

func TestProjectRestoreDryRunJSONListsTheSteps(t *testing.T) {
	root := newProject(t)
	writeScript(t, root, "run.sh", "#DEP: star/2.7.11b\nrun\n")
	relative := vendorArtifact(t, root, "star/2.7.11b", "echo star\n")
	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(relative)
	if err := lock.Publish(root, l); err != nil {
		t.Fatal(err)
	}

	out, err := run(t, "project", "restore", "--dry-run", "--no-prebuilt", "--json")
	if err != nil {
		t.Fatalf("dry run failed: %v\n%s", err, out)
	}
	var report struct {
		SchemaVersion int    `json:"schema_version"`
		Root          string `json:"root"`
		Problems      []any  `json:"problems"`
		Steps         []struct {
			Name     string `json:"name"`
			Action   string `json:"action"`
			Artifact string `json:"artifact"`
			Direct   bool   `json:"direct"`
			Identity struct {
				Scheme string `json:"scheme"`
				SHA256 string `json:"sha256"`
			} `json:"identity"`
		} `json:"steps"`
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	if report.SchemaVersion != 1 || report.Root != root || report.Problems == nil {
		t.Errorf("document = %+v", report)
	}
	if len(report.Steps) != 1 || report.Steps[0].Action != "build" {
		t.Fatalf("steps = %#v", report.Steps)
	}
	if step := report.Steps[0]; step.Artifact != relative || !step.Direct || step.Identity.Scheme == "" || step.Identity.SHA256 == "" {
		t.Errorf("step = %+v, want its vendored directory and full locked identity", step)
	}
}

// An overlay typed to restore selects that pin alone. A key that is no pin is refused, and the refusal does not name a flag.
func TestProjectRestoreTakesOverlays(t *testing.T) {
	root := newProject(t)
	writeScript(t, root, "run.sh", "#DEP: star/2.7.11b\n#DEP: samtools/1.22\nrun\n")
	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(vendorArtifact(t, root, "star/2.7.11b", "echo star\n"))
	l.Pins["samtools/1.22"] = pinOf(vendorArtifact(t, root, "samtools/1.22", "echo samtools\n"))
	if err := lock.Publish(root, l); err != nil {
		t.Fatal(err)
	}
	stepNames := func(args ...string) ([]string, error) {
		out, err := run(t, append([]string{"project", "restore", "--dry-run", "--no-prebuilt", "--json"}, args...)...)
		var report struct {
			Steps []struct {
				Name string `json:"name"`
			} `json:"steps"`
		}
		if jsonErr := json.Unmarshal([]byte(out), &report); jsonErr != nil {
			return nil, err
		}
		var names []string
		for _, step := range report.Steps {
			names = append(names, step.Name)
		}
		return names, err
	}

	if names, err := stepNames(); err != nil || len(names) != 2 {
		t.Errorf("no overlay: steps = %v, %v; want both pins", names, err)
	}
	if names, err := stepNames("star/2.7.11b"); err != nil || len(names) != 1 || names[0] != "star/2.7.11b" {
		t.Errorf("one overlay: steps = %v, %v; want star alone", names, err)
	}
	if names, err := stepNames("star/2.7.11b", "samtools/1.22", "star/2.7.11b"); err != nil || len(names) != 2 {
		t.Errorf("two overlays, one twice: steps = %v, %v; want both once", names, err)
	}
	out, err := run(t, "project", "restore", "--dry-run", "--json", "absent/1.0")
	if err == nil || strings.Contains(out, "--pin") || !strings.Contains(out, "absent/1.0 is not a pin this restore covers") {
		t.Errorf("an absent overlay: %v\n%s", err, out)
	}
}

// --input names the source of an input of a rebuild. An input no overlay declares is refused, and no refusal holds the source.
func TestProjectRestoreTakesInputs(t *testing.T) {
	root := newProject(t)
	writeScript(t, root, "run.sh", "#DEP: gencode/46\nrun\n")
	l := lock.New()
	recipe := "#INPUT: genome arch=noarch url=https://example.invalid/g.fa\necho gencode\n"
	l.Pins["gencode/46"] = pinOf(vendorArtifact(t, root, "gencode/46", recipe))
	if err := lock.Publish(root, l); err != nil {
		t.Fatal(err)
	}
	const source = "https://mirror.example/token-abc123/genome.fa.gz"

	out, err := run(t, "project", "restore", "--dry-run", "--no-prebuilt", "--json", "--input", "genome="+source)
	if err != nil || strings.Contains(out, "token-abc123") {
		t.Errorf("a declared input: %v\n%s", err, out)
	}
	out, err = run(t, "project", "restore", "--dry-run", "--no-prebuilt", "--json", "--input", "typo="+source)
	if err == nil || strings.Contains(out, "token-abc123") || !strings.Contains(out, "no overlay of this restore has an input called typo") {
		t.Errorf("an unknown input: %v\n%s", err, out)
	}
	if _, err = run(t, "project", "restore", "--dry-run", "--input", "genome=not-a-source"); err == nil {
		t.Error("a value that is neither a link nor a file was accepted")
	}
}

// restore has no --pin: the overlays are its arguments.
func TestProjectRestoreHasNoPinFlag(t *testing.T) {
	if newProjectRestoreCmd().Flags().Lookup("pin") != nil {
		t.Error("restore still has --pin")
	}
}

// An unsound lock stops restore before it acquires anything, and says why.
func TestProjectRestoreFailsOnAnInvalidLock(t *testing.T) {
	root := newProject(t)
	writeScript(t, root, "run.sh", "#DEP: star/2.7.11b\nrun\n")
	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf("provenance/star--2.7.11b@000000000000")
	if err := lock.Publish(root, l); err != nil {
		t.Fatal(err)
	}

	if out, err := run(t, "project", "restore", "--no-prebuilt"); err == nil {
		t.Fatalf("restore accepted an invalid lock: %s", out)
	}
}

// An equivalent artifact stands in, and the note says which inputs differ. The
// field names hold colons themselves, so only the colon-and-space ends one.
func TestEquivalentNoteNamesTheInputsThatDiffer(t *testing.T) {
	result := restore.Result{
		Identity: meta.KeyRef{Scheme: "identity-v1", SHA256: "41ab1c2d3e4f5a6b7c8d"},
		Found:    meta.KeyRef{Scheme: "identity-v1", SHA256: "9f2b7e04a1c3d5e6f708"},
		Diffs: []string{
			"input:gtf: 9f2b7e04a1c3 -> 3c81d5e2b7a4",
			"dep:samtools/1.23.1: 11aa22bb33cc -> 44dd55ee66ff",
		},
	}
	got := equivalentNote(result)
	for _, want := range []string{"equivalent, not 41ab1c2d3e4f;", "differs: input:gtf, dep:samtools/1.23.1"} {
		if !strings.Contains(got, want) {
			t.Errorf("note = %q, want it to contain %q", got, want)
		}
	}
	// Digests are for --json, not a restore of many artifacts.
	if strings.Contains(got, "3c81d5e2b7a4") {
		t.Errorf("note = %q carries a digest", got)
	}
}

// With no diffs to name, the note is what it was before diffs existed.
func TestEquivalentNoteWithoutDiffsNamesNothing(t *testing.T) {
	got := equivalentNote(restore.Result{Identity: meta.KeyRef{Scheme: "identity-v1", SHA256: "41ab1c2d3e4f5a6b7c8d"}})
	if want := " (equivalent, not 41ab1c2d3e4f)"; got != want {
		t.Errorf("note = %q, want %q", got, want)
	}
}

// A flag nobody classified is one a submitted rebuild might silently drop.
func TestEveryRestoreFlagHasAJobRule(t *testing.T) {
	cmd := newProjectRestoreCmd()
	cmd.Flags().VisitAll(func(f *pflag.Flag) {
		if _, ok := restoreJobRules[f.Name]; !ok && f.Name != "help" {
			t.Errorf("--%s has no entry in restoreJobRules: say whether a submitted rebuild repeats it", f.Name)
		}
	})
	for name := range restoreJobRules {
		if cmd.Flags().Lookup(name) == nil {
			t.Errorf("restoreJobRules lists --%s, which restore does not have", name)
		}
	}
}

// Each outcome of a run lands on its own step, and a path pin is told apart by its path.
func TestRestoreDocMergesTheRunIntoThePlan(t *testing.T) {
	key := func(hex string) meta.KeyRef { return meta.KeyRef{Scheme: "identity-v1", SHA256: hex} }
	plan := &restore.Plan{Root: "/p", Match: restore.MatchEquivalence, Steps: []restore.Step{
		{Artifact: "a", Name: "a", Identity: key("aa"), Action: restore.ActionBuild},
		{Artifact: "b", Name: "b", Identity: key("bb"), Action: restore.ActionBuild, DependsOn: []string{"a"}},
		{Artifact: "c", Name: "c", Identity: key("cc"), Action: restore.ActionFetch},
		{Artifact: "d", Name: "d", Identity: key("dd"), Action: restore.ActionBuild},
		{Artifact: "e", Name: "e", Identity: key("ee"), Action: restore.ActionAdopt, Destination: "x.sqf"},
		{Artifact: "e", Name: "e", Identity: key("ee"), Action: restore.ActionAdopt, Destination: "y.sqf"},
	}}
	run := &restore.Report{Plan: plan,
		Results: []restore.Result{
			{Artifact: "c", Name: "c", Identity: key("cc"), Found: key("c2"), Outcome: restore.OutcomeBuilt, Path: "/img/c.sqf"},
			{Artifact: "e", Name: "e", Identity: key("ee"), Outcome: restore.OutcomeAdopted, Destination: "y.sqf", Path: "/p/y.sqf"},
		},
		Failures:  []restore.Failure{{Artifact: "a", Name: "a", Reason: "boom"}},
		Blocked:   []restore.Blocked{{Artifact: "b", Name: "b", Cause: "a"}},
		Submitted: []restore.Submitted{{Artifact: "d", Name: "d", JobID: "42", DependsOn: []string{"7"}}},
	}

	doc := restoreDoc(plan, run)
	if doc.Root != "/p" || doc.Match != "equivalence" {
		t.Errorf("root, match = %q, %q", doc.Root, doc.Match)
	}
	want := []struct {
		outcome report.Outcome
		action  report.Action
	}{
		{report.OutcomeFailed, report.ActionBuild},
		{report.OutcomeSkipped, report.ActionBuild},
		{report.OutcomeDone, report.ActionBuild},
		{report.OutcomeSubmitted, report.ActionBuild},
		{report.OutcomeSkipped, report.ActionAdopt},
		{report.OutcomeDone, report.ActionAdopt},
	}
	if len(doc.Steps) != len(want) {
		t.Fatalf("steps = %d, want %d", len(doc.Steps), len(want))
	}
	for i, w := range want {
		step := doc.Steps[i]
		if step.Outcome != w.outcome || step.Action != w.action {
			t.Errorf("step %d = %s/%s, want %s/%s", i, step.Action, step.Outcome, w.action, w.outcome)
		}
	}
	if got := doc.Steps[4]; got.Reason != "not reached" {
		t.Errorf("unreached step reason = %q", got.Reason)
	}
	// The fetch fell back to a build, and a stand-in is reported with its full key.
	if got := doc.Steps[2]; got.Found != key("c2") || got.Path != "/img/c.sqf" {
		t.Errorf("fetched-then-built step = %+v", got)
	}
	if got := doc.Steps[0]; got.Error != "boom" {
		t.Errorf("failed step error = %q", got.Error)
	}
	if got := doc.Steps[1]; got.Cause != "a" || got.Reason == "" {
		t.Errorf("blocked step = %+v", got)
	}
	if got := doc.Steps[3]; got.JobID != "42" || got.Runs != report.RunsJob || len(got.WaitsFor) != 1 {
		t.Errorf("submitted step = %+v", got)
	}
}

// A run that planning stopped has no outcomes, and a dry run has none either.
func TestRestoreDocHasNoOutcomeBeforeAnythingRan(t *testing.T) {
	plan := &restore.Plan{Root: "/p", Steps: []restore.Step{{Artifact: "a", Name: "a", Action: restore.ActionBuild}},
		Problems: []string{"x cannot be built"}}
	for name, run := range map[string]*restore.Report{"dry run": nil, "stopped": {Plan: plan, Problems: plan.Problems}} {
		doc := restoreDoc(plan, run)
		if doc.Steps[0].Outcome != "" || len(doc.Problems) != 1 {
			t.Errorf("%s: step = %+v, problems = %v", name, doc.Steps[0], doc.Problems)
		}
	}
}

// Every step is listed once, in its group. A path pin shows its path, and an empty group is left out.
func TestRestorePlanGroupsEveryStep(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	plan := &restore.Plan{Root: wd, Steps: []restore.Step{
		{Artifact: "base", Name: "ubuntu24/base", Direct: true, Action: restore.ActionAdopt},
		{Artifact: "sam", Name: "samtools/1.22", Direct: true, Action: restore.ActionFetch,
			Remotes: []lock.Remote{{Repository: "ghcr.io/lab/apps"}}},
		{Artifact: "zlib", Name: "zlib/1.3", Action: restore.ActionBuild, InJob: true},
		{Artifact: "star", Name: "star/2.7.11b", Direct: true, Action: restore.ActionBuild, InJob: true,
			RequiresInput: true, DependsOn: []string{"zlib"}},
		{Artifact: "plot", Name: "plotdata/1.0", Direct: true, Action: restore.ActionBuild,
			Destination: "data/plot.sqf"},
		{Artifact: "star", Name: "star/2.7.11b", Direct: true, Action: restore.ActionCopy, Destination: "data/s.sqf"},
		{Artifact: "lic", Name: "triallic/1.0", Direct: true, Action: restore.ActionBuild,
			Problems: []string{"requires input, and there is nothing to answer with"}},
		{Artifact: "use", Name: "trialuse/1.0", Direct: true, Action: restore.ActionBuild, Cause: "lic"},
	}}

	var out strings.Builder
	writeRestorePlan(&out, plan, dir, false)
	want := []string{
		"Installed: 1",
		"  ubuntu24/base",
		"",
		"To install: 5 into " + dir,
		"  samtools/1.22   pull from ghcr.io",
		"  zlib/1.3        build by job     for star/2.7.11b  not kept",
		"  star/2.7.11b    build by job     requires input",
		"  data/plot.sqf   build locally    named plotdata/1.0",
		"  data/s.sqf      copy of star/2.7.11b",
		"",
		"Skipped: 2",
		"  triallic/1.0    requires input, and there is nothing to answer with",
		"  trialuse/1.0    needs triallic/1.0",
		"",
	}
	got := strings.Split(out.String(), "\n")
	if len(got) != len(want) {
		t.Fatalf("plan:\n%s", out.String())
	}
	for i, line := range got {
		// The header ends with the layer the directory is in.
		if line != want[i] && !(i == 3 && strings.HasPrefix(line, want[i]+" (")) {
			t.Errorf("line %d = %q, want %q", i, line, want[i])
		}
	}

	out.Reset()
	writeRestorePlan(&out, &restore.Plan{Root: wd, Steps: plan.Steps[:1]}, dir, false)
	if out.String() != "Installed: 1\n  ubuntu24/base\n" {
		t.Errorf("an installed project:\n%s", out.String())
	}
}

// The job that builds an artifact makes its copies, so a copy reports that job.
func TestRestoreDocReportsTheJobOfACopy(t *testing.T) {
	plan := &restore.Plan{Steps: []restore.Step{
		{Artifact: "star", Name: "star/2.7.11b", Direct: true, Action: restore.ActionBuild},
		{Artifact: "star", Name: "star/2.7.11b", Direct: true, Action: restore.ActionCopy, Destination: "data/s.sqf"},
	}}
	doc := restoreDoc(plan, &restore.Report{Plan: plan, Submitted: []restore.Submitted{{Artifact: "star", JobID: "7"}}})
	for _, step := range doc.Steps {
		if step.Outcome != report.OutcomeSubmitted || step.JobID != "7" {
			t.Errorf("%s: outcome = %s, job = %q", step.Action, step.Outcome, step.JobID)
		}
	}
	if doc.Steps[1].Action != report.ActionCopy {
		t.Errorf("action = %s, want copy", doc.Steps[1].Action)
	}
}

// A job that was already queued is not counted as submitted.
func TestJobsSummaryCountsQueuedApart(t *testing.T) {
	fresh, held := restore.Submitted{}, restore.Submitted{Queued: true}
	for want, jobs := range map[string][]restore.Submitted{
		"2 scheduler jobs submitted":                  {fresh, fresh},
		"1 scheduler job already queued":              {held},
		"1 scheduler job submitted, 1 already queued": {fresh, held},
	} {
		if got := jobsSummary(jobs); got != want {
			t.Errorf("jobsSummary = %q, want %q", got, want)
		}
	}
}

func lockBytes(t *testing.T, root string) string {
	t.Helper()
	data, err := os.ReadFile(lock.FilePath(root))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// An installed row names the layer the overlay is in. A path pin and a path in no layer have none.
func TestRestorePlanNamesTheLayerOfAnInstalledOverlay(t *testing.T) {
	root := t.TempDir()
	kept := filepath.Join(lock.ImagesPath(root), "store", "star--2.7.11b@9f2c1ab03e55.sqf")
	var out strings.Builder
	writeRestorePlan(&out, &restore.Plan{Root: root, Steps: []restore.Step{
		{Artifact: "star", Name: "star/2.7.11b", Action: restore.ActionAdopt, Path: kept},
		{Artifact: "sam", Name: "samtools/1.22", Action: restore.ActionAdopt, Path: filepath.Join(root, "sam.sqf")},
	}}, "", false)
	want := "Installed: 2\n  star/2.7.11b    project layer\n  samtools/1.22\n"
	if out.String() != want {
		t.Errorf("plan = %q, want %q", out.String(), want)
	}
}
