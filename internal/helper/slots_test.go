package helper

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/runtime/mount"
	"github.com/condatainer/condatainer/internal/runtime/mount/mounttest"
	"github.com/condatainer/condatainer/internal/settings/settingstest"
)

func slotDecls(t *testing.T, text string) []mount.Decl {
	t.Helper()
	decls, err := mount.ParseHelper([]byte("#!/bin/bash\n" + text))
	if err != nil {
		t.Fatal(err)
	}
	return decls
}

func TestResolveSlotsMountsDefaultsAndFlagsInDeclaredOrder(t *testing.T) {
	dir := installOverlays(t)
	human := mounttest.Image(t, dir, "grch38/genome/gencode", []meta.EnvVar{{Key: "GENOME_FASTA", Value: "{prefix}/h.fa"}})
	mouse := mounttest.Image(t, dir, "grcm39/genome/gencode", []meta.EnvVar{{Key: "GENOME_FASTA", Value: "{prefix}/m.fa"}})
	gtf := mounttest.Image(t, dir, "grch38/gtf/gencode/47", []meta.EnvVar{{Key: "ANNOTATION_GTF", Value: "{prefix}/a.gtf"}})
	decls := slotDecls(t, "#SLOT: genome default=grch38/genome/gencode env=GENOME_FASTA desc=genome\n#SLOT: annotation default=grch38/gtf/gencode/47 env=ANNOTATION_GTF desc=annotation\n")

	got, err := ResolveSlots(context.Background(), t.TempDir(), decls, nil, true, &Preparation{})
	if err != nil {
		t.Fatal(err)
	}
	if paths := slotPaths(got); !slices.Equal(paths, []string{human, gtf}) {
		t.Errorf("default paths = %v, want the genome then the annotation", paths)
	}
	if got[0].Name != "grch38/genome/gencode" || got[0].Binding.Source != mount.FromDefault {
		t.Errorf("first mount = %+v", got[0])
	}

	got, err = ResolveSlots(context.Background(), t.TempDir(), decls, []string{"genome=grcm39/genome/gencode"}, true, &Preparation{})
	if err != nil {
		t.Fatal(err)
	}
	if paths := slotPaths(got); !slices.Equal(paths, []string{mouse, gtf}) || got[0].Binding.Source != mount.FromFlag {
		t.Errorf("flag paths = %v, want the mouse genome by flag, still first", paths)
	}
}

func TestResolveSlotsRefusesWhatTheOverlayLacks(t *testing.T) {
	dir := installOverlays(t)
	mounttest.Image(t, dir, "grch38/genome/gencode", []meta.EnvVar{{Key: "GENOME_FASTA", Value: "{prefix}/h.fa"}})
	decls := slotDecls(t, "#SLOT: genome default=grch38/genome/gencode env=GENOME_FASTA,GENOME_FAI desc=genome\n")

	_, err := ResolveSlots(context.Background(), t.TempDir(), decls, nil, true, &Preparation{})
	if err == nil || !strings.Contains(err.Error(), "does not export GENOME_FAI") {
		t.Fatalf("err = %v, want the missing variable named", err)
	}
}

func TestResolveSlotsRefusesTwoSlotsExportingOneVariable(t *testing.T) {
	dir := installOverlays(t)
	mounttest.Image(t, dir, "a/genome", []meta.EnvVar{{Key: "REF", Value: "{prefix}/a.fa"}})
	mounttest.Image(t, dir, "b/genome", []meta.EnvVar{{Key: "REF", Value: "{prefix}/b.fa"}})
	decls := slotDecls(t, "#SLOT: one default=a/genome env=REF desc=one\n#SLOT: two default=b/genome env=REF desc=two\n")

	_, err := ResolveSlots(context.Background(), t.TempDir(), decls, nil, true, &Preparation{})
	if err == nil || !strings.Contains(err.Error(), "both export REF with different values") {
		t.Fatalf("err = %v, want the collision named", err)
	}
}

func TestResolveSlotsReportsAnUnboundSlot(t *testing.T) {
	installOverlays(t)
	decls := slotDecls(t, "#SLOT: genome desc=genome\n#SLOT: extra optional=true desc=extra\n")

	_, err := ResolveSlots(context.Background(), t.TempDir(), decls, nil, true, &Preparation{})
	var unbound *mount.UnboundError
	if !errors.As(err, &unbound) || len(unbound.Slots) != 1 || unbound.Slots[0].Name != "genome" {
		t.Fatalf("err = %v, want genome reported unbound", err)
	}
}

func TestResolveSlotsLeavesAnOptionalSlotUnbound(t *testing.T) {
	installOverlays(t)
	decls := slotDecls(t, "#SLOT: extra optional=true desc=extra\n")

	got, err := ResolveSlots(context.Background(), t.TempDir(), decls, nil, true, &Preparation{})
	if err != nil || len(got) != 0 {
		t.Fatalf("mounts = %v, err = %v, want nothing mounted", got, err)
	}
}

func TestPrintSlotsListsDefaultsChoicesAndNeeds(t *testing.T) {
	decls := slotDecls(t, "#SLOT: genome default=a/g choices=a/g,b/g env=GENOME_FASTA desc=genome\n"+
		"#SLOT: index desc=index\n#SLOT: extra optional=true bin=tool desc=extra\n#SLOT: ann default=a/x choices=a/x,* desc=ann\n"+
		"#SLOT: star min=2.5 bin=STAR desc=star\n")

	var out strings.Builder
	printSlots(&out, decls, 80)
	got := out.String()
	for _, want := range []string{
		"Slots (--slot NAME=OVERLAY):",
		"genome       genome",
		"default: a/g",
		"choices: a/g, b/g",
		"needs: $GENOME_FASTA",
		"index        index\n               required",
		"extra        extra\n               optional",
		"needs: tool on PATH",
		"suggested: a/x",
		"star         star\n               required\n               range: min=2.5",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("slots help lacks %q:\n%s", want, got)
		}
	}
	for _, line := range strings.Split(got, "\n") {
		if len(line) > 80 {
			t.Errorf("line over 80 columns: %q", line)
		}
	}
	var none strings.Builder
	printSlots(&none, nil, 80)
	if none.Len() != 0 {
		t.Errorf("no slots printed %q", none.String())
	}
}

func TestRestoreSlotsKeepsWhatTheScriptStillTakes(t *testing.T) {
	decls := slotDecls(t, "#SLOT: genome choices=a/genome/49 desc=genome\n#SLOT: index desc=index\n#SLOT: ann choices=a/ann,* desc=ann\n")
	recorded := map[string]string{
		"genome": "a/genome/49", // one of the choices
		"index":  "a/star/2.7",
		"ann":    "z/ann/1", // outside the choices, but the list is open
		"gone":   "x/y/1",   // no longer declared
	}
	got := RestoreSlots(decls, recorded, "")
	want := []string{"genome=a/genome/49", "index=a/star/2.7", "ann=z/ann/1"}
	if !slices.Equal(got, want) {
		t.Errorf("RestoreSlots = %v, want %v", got, want)
	}

	recorded["genome"] = "b/genome/1"
	if got := RestoreSlots(decls, recorded, ""); slices.Contains(got, "genome=b/genome/1") {
		t.Errorf("a closed list kept an overlay outside its choices: %v", got)
	}
	if got := RestoreSlots(decls, nil, ""); got != nil {
		t.Errorf("no record gave %v", got)
	}
}

// History records the overlay's whole name, which is the choice under the distro it was mounted on.
func TestRestoreSlotsKeepsADistroOverlayOfAChoice(t *testing.T) {
	decls := slotDecls(t, "#SLOT: r choices=r/4.5.3 desc=r\n")
	recorded := map[string]string{"r": "ubuntu24/r/4.5.3"}
	if got := RestoreSlots(decls, recorded, "ubuntu24"); !slices.Equal(got, []string{"r=ubuntu24/r/4.5.3"}) {
		t.Errorf("on its own distro: %v", got)
	}
	if got := RestoreSlots(decls, recorded, "ubuntu22"); got != nil {
		t.Errorf("on another distro: %v", got)
	}
}

func TestHelperRunRecordsSlotsInHistory(t *testing.T) {
	plan := &RunPlan{Slots: []SlotMount{
		{Binding: mount.Binding{Decl: mount.Decl{Name: "genome"}}, Name: "grch38/genome/gencode/49"},
		{Binding: mount.Binding{Decl: mount.Decl{Name: "index"}}, Name: "grch38/star/2.7.11b"},
		{Binding: mount.Binding{Decl: mount.Decl{Name: "ref"}, Requested: "./ref.sqf"}, Name: "samtools/1.24"},
	}}
	run := HelperRun{ID: "x", Slots: plan.SlotNames()}
	data, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	var back HelperRun
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if back.Slots["genome"] != "grch38/genome/gencode/49" || back.Slots["index"] != "grch38/star/2.7.11b" || back.Slots["ref"] != "./ref.sqf" {
		t.Errorf("slots = %v", back.Slots)
	}
	if (&RunPlan{}).SlotNames() != nil {
		t.Error("a plan with no slots should record none")
	}
	if data, _ := json.Marshal(HelperRun{ID: "y"}); strings.Contains(string(data), "slots") {
		t.Errorf("a run with no slots wrote %s", data)
	}
}

// A replayed run mounts the distro overlay it recorded, with an app of the short name installed beside it.
func TestResolveSlotsReplaysTheDistroOverlay(t *testing.T) {
	dir := installOverlays(t)
	distro, err := SlotDistro(t.TempDir(), true)
	if err != nil {
		t.Fatal(err)
	}
	want := mounttest.OS(t, dir, distro+"/r/4.5.3")
	decls := slotDecls(t, "#SLOT: r default=r/4.5.3 choices=r/4.5.3 desc=r\n")
	first, err := ResolveSlots(context.Background(), t.TempDir(), decls, nil, true, &Preparation{})
	if err != nil || !slices.Equal(slotPaths(first), []string{want}) {
		t.Fatalf("the first run: %+v, err = %v", first, err)
	}
	mounttest.App(t, dir, "r/4.5.3", nil)
	values := RestoreSlots(decls, (&RunPlan{Slots: first}).SlotNames(), distro)
	again, err := ResolveSlots(context.Background(), t.TempDir(), decls, values, true, &Preparation{})
	if err != nil || !slices.Equal(slotPaths(again), []string{want}) {
		t.Errorf("the replay of %v: %+v, err = %v", values, again, err)
	}
}

// A closed list completes a value against its choices, whatever else is installed.
func TestResolveSlotsCompletesAgainstTheChoices(t *testing.T) {
	dir := installOverlays(t)
	old := mounttest.App(t, dir, "samtools/1.24", nil)
	mounttest.App(t, dir, "samtools/1.25", nil)
	decls := slotDecls(t, "#SLOT: tool default=samtools/1.24 choices=samtools/1.24 desc=tool\n")

	// samtools/1 completes to the one choice, though a newer samtools is installed.
	got, err := ResolveSlots(context.Background(), t.TempDir(), decls, []string{"tool=samtools/1"}, true, &Preparation{})
	if err != nil || !slices.Equal(slotPaths(got), []string{old}) || got[0].Name != "samtools/1.24" {
		t.Fatalf("a partial name that completes to a choice: %+v, err = %v", got, err)
	}
	if _, err = ResolveSlots(context.Background(), t.TempDir(), decls, []string{"tool=nothing/1.0"}, true, &Preparation{}); err == nil ||
		!strings.Contains(err.Error(), "cannot be bound to nothing/1.0") {
		t.Errorf("a value no choice answers: err = %v", err)
	}
}

// An optional slot is never built: a choice that is not installed is skipped.
func TestResolveSlotsSkipsAnOptionalSlotNotInstalled(t *testing.T) {
	installOverlays(t)
	decls := slotDecls(t, "#SLOT: igv optional=true choices=igv/2.19.9 desc=igv\n")
	var log strings.Builder
	ctx := logging.WithLogger(context.Background(), slog.New(slog.NewTextHandler(&log, nil)))
	got, err := ResolveSlots(ctx, t.TempDir(), decls, []string{"igv=igv/2.19.9"}, true, &Preparation{})
	if err != nil || len(got) != 0 {
		t.Fatalf("mounts = %v, err = %v, want nothing mounted", got, err)
	}
	if !strings.Contains(log.String(), "slot igv: igv/2.19.9 is not installed, skipped") {
		t.Errorf("log = %q, want the skipped note", log.String())
	}
}

// A data overlay is named in full, so a shorter name does not reach it.
func TestResolveSlotsDoesNotCompleteADataName(t *testing.T) {
	dir := installOverlays(t)
	mounttest.Image(t, dir, "grch38/genome/gencode", nil)
	decls := slotDecls(t, "#SLOT: genome choices=grch38/genome/gencode desc=genome\n")
	if _, err := ResolveSlots(context.Background(), t.TempDir(), decls, []string{"genome=grch38/genome"}, true, &Preparation{}); err == nil ||
		!strings.Contains(err.Error(), "cannot be bound to grch38/genome") {
		t.Errorf("a partial data name: err = %v", err)
	}
}

// Standing in a project, a slot overlay that no pin answers mounts from what is installed, and the launch says so.
func TestResolveSlotsNotesAnUnpinnedOverlayInAProject(t *testing.T) {
	dir := installOverlays(t)
	mounttest.Image(t, dir, "grch38/genome/gencode", nil)
	root := t.TempDir()
	if err := lock.Publish(root, lock.New()); err != nil {
		t.Fatal(err)
	}
	decls := slotDecls(t, "#SLOT: genome default=grch38/genome/gencode desc=genome\n")

	var log strings.Builder
	ctx := logging.WithLogger(context.Background(), slog.New(slog.NewTextHandler(&log, nil)))
	if _, err := ResolveSlots(ctx, root, decls, nil, false, &Preparation{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "slot genome: grch38/genome/gencode -> grch38/genome/gencode (not pinned)") {
		t.Errorf("log = %q, want the unpinned note", log.String())
	}

	// Outside a project there is nothing to be pinned in.
	log.Reset()
	if _, err := ResolveSlots(ctx, t.TempDir(), decls, nil, true, &Preparation{}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(log.String(), "not pinned") {
		t.Errorf("log = %q, want no note outside a project", log.String())
	}
}

// A run records the distro's full name, and the same slot takes it back on that distro only.
func TestRestoreSlotsOfALinePerDistro(t *testing.T) {
	decls := slotDecls(t, "#SLOT: r distro=ubuntu22 choices=r/4.4.3\n#SLOT: r distro=ubuntu24 choices=r/4.6.1\n")
	recorded := map[string]string{"r": "ubuntu24/r/4.6.1"}
	if got := RestoreSlots(decls, recorded, "ubuntu24"); !slices.Equal(got, []string{"r=ubuntu24/r/4.6.1"}) {
		t.Errorf("on its distro = %v", got)
	}
	for _, distro := range []string{"ubuntu22", "ubuntu26"} {
		if got := RestoreSlots(decls, recorded, distro); got != nil {
			t.Errorf("on %s = %v, want nothing", distro, got)
		}
		if got := FilterSlots(decls, recorded, distro); got != nil {
			t.Errorf("filtered on %s = %v, want nothing", distro, got)
		}
	}
}

// The distro's overlay is mounted, and an app of the same release does not answer for it.
func TestResolveSlotsMountsTheDistroOverlayOfADistroLine(t *testing.T) {
	dir := installOverlays(t)
	mounttest.Image(t, dir, "r/4.6.1", nil)
	os := mounttest.Image(t, dir, "ubuntu24/r/4.6.1", nil)
	settingstest.Override(t, "default_distro", "ubuntu24")
	decls := slotDecls(t, "#SLOT: r distro=ubuntu24 default=r/4.6.1 choices=r/4.6.1\n")

	for _, values := range [][]string{nil, {"r=r/4.6.1"}} {
		got, err := ResolveSlots(context.Background(), t.TempDir(), decls, values, true, &Preparation{})
		if err != nil || len(got) != 1 || got[0].Path != os || got[0].Name != "ubuntu24/r/4.6.1" {
			t.Errorf("%v: %+v, %v", values, got, err)
		}
	}
}

func TestSlotsOfALinePerDistroInHelpAndConfig(t *testing.T) {
	decls := slotDecls(t, "#SLOT: r distro=ubuntu24 default=r/4.6.1 choices=r/4.6.1,r/4.5.3\n#SLOT: r distro=ubuntu22 default=r/4.4.3 choices=r/4.4.3\n")

	var out strings.Builder
	printSlots(&out, mount.ForDistro(decls, "ubuntu24"), 0)
	for _, want := range []string{" (for ubuntu24)\n", "default: r/4.6.1\n", "choices: r/4.6.1, r/4.5.3\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("help lacks %q:\n%s", want, out.String())
		}
	}
	out.Reset()
	printSlots(&out, mount.ForDistro(decls, "ubuntu26"), 0)
	if !strings.Contains(out.String(), "no line for ubuntu26, so it cannot start") {
		t.Errorf("help on a distro with no line:\n%s", out.String())
	}

	h := helperscript.Header{Slots: mount.ForDistro(decls, "ubuntu24")}
	if err := CheckConfigKey(h, "slot.r", "r/4.5.3"); err != nil {
		t.Errorf("a choice of the line: %v", err)
	}
	if err := CheckConfigKey(h, "slot.r", "r/4.4.3"); err == nil {
		t.Error("a choice of another distro's line was saved")
	}
	if got := WithSavedSlots(decls, map[string]string{"slot.r": "r/4.5.3"}, nil); !slices.Equal(got, []string{"r=r/4.5.3"}) {
		t.Errorf("saved = %v, want the slot once", got)
	}
}
