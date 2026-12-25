package cmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/runtime/mount"
	"github.com/condatainer/condatainer/internal/runtime/mount/mounttest"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/settings/settingstest"
	"github.com/condatainer/condatainer/internal/utils"
)

// installSlotImages makes the overlays the installed set and returns their folder.
func installSlotImages(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	prevSources, prevPaths := config.Global.Sources, config.GlobalDataPaths
	config.Global.Sources = []catalog.Spec(nil)
	settingstest.Override(t, "default_distro", "ubuntu24")
	config.GlobalDataPaths.ImagesDirs = []string{dir}
	config.ResetCatalog()
	t.Cleanup(func() {
		config.Global.Sources, config.GlobalDataPaths = prevSources, prevPaths
		config.ResetCatalog()
	})
	t.Chdir(t.TempDir())
	return dir
}

func slotScript(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "run.sh")
	if err := os.WriteFile(path, []byte("#!/bin/bash\n"+text+"echo hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPlanSlotsMountsAndRepeatsExactNames(t *testing.T) {
	dir := installSlotImages(t)
	human := mounttest.Image(t, dir, "grch38/genome/gencode", []meta.EnvVar{{Key: "GENOME_FASTA", Value: "{prefix}/h.fa"}})
	mouse := mounttest.Image(t, dir, "grcm39/genome/gencode", []meta.EnvVar{{Key: "GENOME_FASTA", Value: "{prefix}/m.fa"}})
	script := slotScript(t, "#SLOT: genome default=grch38/genome/gencode env=GENOME_FASTA\n")

	plan, err := planSlots(context.Background(), readRunHeader(t, script), nil, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(plan.Paths(), []string{human}) || !slices.Equal(plan.Flags(), []string{"--slot=" + utils.ShellQuote("genome=grch38/genome/gencode")}) {
		t.Errorf("paths = %v, flags = %v, want the default and its exact name", plan.Paths(), plan.Flags())
	}

	plan, err = planSlots(context.Background(), readRunHeader(t, script), []string{"genome=grcm39/genome/gencode"}, "", false)
	if err != nil || !slices.Equal(plan.Paths(), []string{mouse}) || plan.Mounts[0].Binding.Source != mount.FromFlag {
		t.Errorf("plan = %+v, err = %v, want the flag to win over the default", plan, err)
	}
}

func TestPlanSlotsRefuses(t *testing.T) {
	dir := installSlotImages(t)
	mounttest.Image(t, dir, "grch38/genome/gencode", []meta.EnvVar{{Key: "GENOME_FASTA", Value: "{prefix}/h.fa"}})
	script := slotScript(t, "#SLOT: genome default=grch38/genome/gencode env=GENOME_FASTA,GENOME_FAI\n")

	if _, err := planSlots(context.Background(), readRunHeader(t, script), nil, "", false); err == nil || !strings.Contains(err.Error(), "does not export GENOME_FAI") {
		t.Errorf("a missing variable: err = %v", err)
	}

	script = slotScript(t, "#SLOT: genome default=grch38/genome/gencode\n")
	_, err := planSlots(context.Background(), readRunHeader(t, script), []string{"genome=nothing/here"}, "", false)
	var missing *errSlotUnresolved
	if !errors.As(err, &missing) || len(missing.Unresolved) != 1 || missing.Unresolved[0].Shown() != "nothing/here (slot genome)" {
		t.Errorf("an overlay that is not installed: err = %v", err)
	}

	script = slotScript(t, "#SLOT: index\n")
	_, err = planSlots(context.Background(), readRunHeader(t, script), nil, "", false)
	var unbound *mount.UnboundError
	if !errors.As(err, &unbound) {
		t.Errorf("a slot with nothing to bind: err = %v", err)
	}
}

func TestPlanSlotsWithNoSlotsIsNil(t *testing.T) {
	installSlotImages(t)
	plan, err := planSlots(context.Background(), readRunHeader(t, slotScript(t, "#DEP: samtools\n")), nil, "", false)
	if err != nil || plan != nil || plan.Paths() != nil || plan.Flags() != nil {
		t.Errorf("plan = %v, err = %v, want nothing", plan, err)
	}
	if _, err := planSlots(context.Background(), readRunHeader(t, slotScript(t, "")), []string{"genome=a/b"}, "", false); err == nil ||
		!strings.Contains(err.Error(), "declares no slots") {
		t.Errorf("a --slot for a script with no slots: err = %v", err)
	}
}

func TestSlotSubjectsFeedConditionalHeaders(t *testing.T) {
	dir := installSlotImages(t)
	mounttest.Image(t, dir, "grch38/genome/gencode/49", nil)
	mounttest.Image(t, dir, "grcm39/genome/gencode/37", nil)
	script := slotScript(t, "#SLOT: genome default=grch38/genome/gencode/49\n#MEM: 8G\n#MEM: 32G slot.genome=grcm39\n#TIME: 2h\n")

	for _, tc := range []struct {
		values []string
		mem    int64
		why    string
	}{
		{nil, 8 << 10, "no condition matched"},
		{[]string{"genome=grcm39/genome/gencode/37"}, 32 << 10, "genome matched grcm39"},
	} {
		header := readRunHeader(t, script)
		plan, err := planSlots(context.Background(), header, tc.values, "", false)
		if err != nil {
			t.Fatal(err)
		}
		specs, err := scheduler.ReadScriptSpecsFor(script, header.Job, slotSubjects(plan))
		if err != nil {
			t.Fatal(err)
		}
		if specs.Spec.MemPerNodeMB != tc.mem || len(specs.Conditions) != 1 || specs.Conditions[0].Because != tc.why {
			t.Errorf("%v: mem = %d, conditions = %+v, want %d and %q", tc.values, specs.Spec.MemPerNodeMB, specs.Conditions, tc.mem, tc.why)
		}
	}
}

// A script whose slots cannot bind binds nothing, so a conditional header takes its line with no condition.
func TestSlotSubjectsTakeTheFallbackWhenUnbound(t *testing.T) {
	installSlotImages(t)
	script := slotScript(t, "#SLOT: genome\n#MEM: 8G\n#MEM: 32G slot.genome=grcm39\n")
	header := readRunHeader(t, script)
	plan, err := planSlots(context.Background(), header, nil, "", false)
	if err == nil || plan != nil {
		t.Fatalf("plan = %v, err = %v, want an unbound slot", plan, err)
	}
	specs, err := scheduler.ReadScriptSpecsFor(script, header.Job, slotSubjects(plan))
	if err != nil || specs.Spec.MemPerNodeMB != 8<<10 {
		t.Fatalf("specs = %+v, err = %v", specs, err)
	}
}

// A closed list completes a value against its choices: a partial tool name reaches a choice, though a newer release is installed.
func TestPlanSlotsCompletesAgainstTheChoices(t *testing.T) {
	dir := installSlotImages(t)
	old := mounttest.App(t, dir, "samtools/1.24", nil)
	mounttest.App(t, dir, "samtools/1.25", nil)
	script := slotScript(t, "#SLOT: tool default=samtools/1.24 choices=samtools/1.24\n")

	plan, err := planSlots(context.Background(), readRunHeader(t, script), []string{"tool=samtools/1"}, "", false)
	if err != nil || !slices.Equal(plan.Paths(), []string{old}) || plan.Mounts[0].Name != "samtools/1.24" {
		t.Fatalf("a partial name that completes to a choice: plan = %v, err = %v", plan, err)
	}
	// A choice that is not installed is reported missing by its name.
	header := readRunHeader(t, slotScript(t, "#SLOT: r choices=r/4.5.1,r/4.4.3\n"))
	_, err = planSlots(context.Background(), header, []string{"r=r/4.4"}, "", false)
	var missing *errSlotUnresolved
	if !errors.As(err, &missing) || len(missing.Unresolved) != 1 || missing.Unresolved[0].Shown() != "r/4.4.3 (slot r)" {
		t.Errorf("a choice not installed: err = %v", err)
	}
}

// A data overlay is named in full: a shorter name finds nothing, so a slot cannot be bound to it that way.
func TestPlanSlotsDoesNotCompleteADataName(t *testing.T) {
	dir := installSlotImages(t)
	mounttest.Image(t, dir, "grch38/genome/gencode", nil)
	script := slotScript(t, "#SLOT: genome\n")
	_, err := planSlots(context.Background(), readRunHeader(t, script), []string{"genome=grch38/genome"}, "", false)
	var missing *errSlotUnresolved
	if !errors.As(err, &missing) {
		t.Fatalf("a partial data name: err = %v, want it reported as not installed", err)
	}
	if _, err := planSlots(context.Background(), readRunHeader(t, script), []string{"genome=grch38/genome/gencode"}, "", false); err != nil {
		t.Errorf("the full data name: %v", err)
	}
}

// The #DEP: and #SLOT: lines mount in the order the header writes them, so the overlay a script lists last is topmost in its type.
func TestDeclaredOverlaysFollowTheHeader(t *testing.T) {
	script := slotScript(t, "#DEP: alpha/1\n#SLOT: r choices=r/4.5.1 desc=r\n#DEP: zeta/2\n#SLOT: tool choices=samtools/1.24\n")
	header := readRunHeader(t, script)
	slots := &slotPlan{Mounts: []slotMount{
		{Binding: mount.Binding{Decl: header.Slots[1]}, Path: "/img/samtools.sqf"},
		{Binding: mount.Binding{Decl: header.Slots[0]}, Path: "/img/r.sqf"},
	}}
	got := declaredOverlays(header, []string{"/img/alpha.sqf", "/img/zeta.sqf"}, nil, slots)
	if want := []string{"/img/alpha.sqf", "/img/r.sqf", "/img/zeta.sqf", "/img/samtools.sqf"}; !slices.Equal(got, want) {
		t.Errorf("overlays = %v, want %v", got, want)
	}
	if got := declaredOverlays(header, []string{"/img/alpha.sqf", "/img/zeta.sqf"}, nil, nil); !slices.Equal(got, []string{"/img/alpha.sqf", "/img/zeta.sqf"}) {
		t.Errorf("no slots: overlays = %v", got)
	}
}

// A slot is written as a #DEP: line is: what was bound, what it mounts, and whether it has a pin of its own.
func TestSlotIsWrittenAsADependency(t *testing.T) {
	identity := "sha256:b18aa0da7937f2935760ec73462653c0260563da70f07d3369656316c62ec51d"
	bound := func(value string) mount.Binding { return mount.Binding{Requested: value} }
	for want, m := range map[string]slotMount{
		"samtools/1 → samtools/1.24@b18aa0da7937  (not pinned)": {Binding: bound("samtools/1"), Name: "samtools/1.24", InProject: true, Mount: project.Mount{Identity: identity, Borrowed: true}},
		"samtools/1.24 → samtools/1.24@b18aa0da7937":            {Binding: bound("samtools/1.24"), Name: "samtools/1.24", InProject: true, Mount: project.Mount{Identity: identity}},
		"samtools → samtools/1.24":                              {Binding: bound("samtools"), Name: "samtools/1.24"},
		"samtools/1.24":                                         {Binding: bound("samtools/1.24"), Name: "samtools/1.24"},
		"./ref.sqf  (not pinned)":                               {Binding: bound("./ref.sqf"), Name: "star/2.7.11b", InProject: true, Mount: project.Mount{Unpinned: true}},
	} {
		if got := withNotes(m.written()); got != want {
			t.Errorf("written = %q, want %q", got, want)
		}
	}
}

// A job repeats a file as it was bound, never by the name its overlay records.
func TestSlotFlagsRepeatAFileAsBound(t *testing.T) {
	plan := &slotPlan{Mounts: []slotMount{{
		Binding: mount.Binding{Decl: mount.Decl{Name: "ref"}, Requested: "./ref.sqf"}, Name: "samtools/1.24",
	}}}
	if want := []string{"--slot=" + utils.ShellQuote("ref=./ref.sqf")}; !slices.Equal(plan.Flags(), want) {
		t.Errorf("flags = %v, want %v", plan.Flags(), want)
	}
}

// A dry run lists every slot in the order declared, also when the overlay of one is missing.
func TestPrintDryRunSlotsListsEverySlotWhenOneIsMissing(t *testing.T) {
	dir := installSlotImages(t)
	mounttest.App(t, dir, "samtools/1.24", nil)
	header := readRunHeader(t, slotScript(t, "#SLOT: genome default=nothing/here\n#SLOT: tool default=samtools/1.24\n"))
	out := captureFile(t, &os.Stdout, func() { printDryRunSlots(context.Background(), header, "", false) })
	missing, found := strings.Index(out, "nothing/here  (not installed)"), strings.Index(out, "samtools/1.24  (default)")
	if !strings.Contains(out, "  genome ") || missing < 0 || found < missing {
		t.Errorf("slots = %q", out)
	}
}
