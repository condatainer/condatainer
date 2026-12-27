package cmd

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/build"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/report"
	"github.com/condatainer/condatainer/internal/runtime/usage"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/utils"
)

// createTyped maps each name a build was asked for to what the user typed, so
// the plan can show where an expanded name came from and which lines the user
// did not ask for.
var createTyped = map[string]string{}

// createNewer maps an installed name a bare or partial name resolved to the newer version the sources offer.
var createNewer = map[string]string{}

// newerPending is set when the hint about a newer version waits for a build that has not finished.
var newerPending bool

// planShown is set when the caller has printed the plan, so a build it starts prints none of its own.
var planShown bool

// createPlanDir is the images directory a new build installs into.
var createPlanDir string

// typedName records that name was asked for, as typed.
func typedName(name, typed string) {
	createTyped[name] = typed
}

// reportCreatePlan ends a dry run: the plan as text, or the steps document with
// --json. It builds, pulls and submits nothing.
func reportCreatePlan(steps []build.PlannedStep) {
	if !createJSON {
		printPlan(os.Stdout, steps, true)
		return
	}
	doc := &report.Steps{Steps: make(report.List[report.Step], 0, len(steps))}
	dependents := dependentsOf(steps)
	for _, step := range steps {
		out := reportStep(step)
		out.Dependents = dependents[step.Name]
		doc.Steps = append(doc.Steps, out)
	}
	if err := report.Write(os.Stdout, doc); err != nil {
		ExitWithError("%v", err)
	}
}

// showPlan prints the plan of a run that is about to build.
func showPlan(steps []build.PlannedStep) {
	printPlan(os.Stdout, steps, false)
}

// printPlan writes the plan to w unless -q is set. An installed name is a line
// above the block, and a plan with nothing left to build has no block.
func printPlan(w io.Writer, steps []build.PlannedStep, dryRun bool) {
	if utils.QuietMode {
		return
	}
	writePlan(w, steps, planContext{typed: createTyped, newer: createNewer, dir: createPlanDir, update: createUpdate && !createStore}, dryRun)
}

// planContext is what a plan shows beyond the steps.
//   - typed holds each name that was asked for, mapped to what was typed.
//   - newer maps an installed name to a newer version on offer.
//   - dir is the images directory a new build installs into. A file there or in another images directory is shown by name, any other by its path.
//   - from maps a file's path to the source that builds it.
type planContext struct {
	typed  map[string]string
	newer  map[string]string
	dir    string
	update bool
	from   map[string]string
}

// writePlan lays out the steps for w.
//   - The hint about a newer version follows the block. When a local build comes next it waits until the build has finished.
func writePlan(w io.Writer, steps []build.PlannedStep, pc planContext, dryRun bool) {
	installed, block, newer := planLines(steps, pc)
	for _, line := range installed {
		fmt.Fprintln(w, line)
	}
	if len(installed) > 0 && len(block) > 0 {
		fmt.Fprintln(w)
	}
	for _, line := range block {
		fmt.Fprintln(w, line)
	}
	if newer {
		if dryRun || len(block) == 0 || slices.ContainsFunc(steps, func(s build.PlannedStep) bool { return s.InJob }) {
			printNewerHint()
		} else {
			newerPending = true
		}
	}
	if dryRun {
		fmt.Fprintln(w, "Dry run: nothing was built, pulled or submitted.")
	}
}

// planLines returns the installed lines and the plan block for steps, and whether an installed line says a newer version exists.
//   - An installed step has a line, and no row. It says what was typed when that differs, and the newer version when there is one.
//   - A file in an images directory is shown by its name, any other by its path.
//   - The header names the layer of the files shown by name. When there are several, each row names its own.
//   - A name that was typed has no "for" note. One that was expanded says what was typed.
func planLines(steps []build.PlannedStep, pc planContext) (installed, block []string, newer bool) {
	dependents := dependentsOf(steps)
	var rows []planRow
	var dirs []string // the images directory of each row, or "" for a path
	for _, s := range steps {
		if s.Installed {
			installed = append(installed, installedLine(s, pc))
			newer = newer || pc.newer[s.Name] != ""
			continue
		}
		row := planRow{name: s.Name, action: planAction(s, pc.update && utils.FileExists(s.Path))}
		dir := filepath.Dir(s.Path)
		if dir != pc.dir && !slices.Contains(config.GetImageSearchPaths(), dir) {
			dir = ""
			row.name = utils.WorkingPath(s.Path)
			if filepath.Base(s.Path) != image.EncodeArtifactName(s.Name)+filepath.Ext(s.Path) {
				row.notes = append(row.notes, "named "+s.Name)
			}
		}
		if from, ok := pc.typed[s.Name]; ok {
			if from != s.Name {
				row.notes = append(row.notes, "typed "+from)
			}
		} else if deps := dependents[s.Name]; len(deps) > 0 {
			row.notes = append(row.notes, forNote(deps))
		}
		if src := pc.from[s.Path]; src != "" {
			row.notes = append(row.notes, "from "+src)
		}
		if s.RequiresInput {
			row.notes = append(row.notes, "requires input")
		}
		for _, in := range s.Inputs {
			row.notes = append(row.notes, inputNote(in))
		}
		rows = append(rows, row)
		dirs = append(dirs, dir)
	}
	if len(rows) == 0 {
		return installed, nil, newer
	}
	into := nameLayers(rows, dirs)
	return installed, append([]string{planHeader(len(rows)) + into}, planTable(rows, 0)...), newer
}

// nameLayers returns the tail of the header for rows that go into dirs, where "" is a row shown by its path.
//   - One layer is named in the tail. Of several the tail gives the count, and each row's action is followed by its layer.
func nameLayers(rows []planRow, dirs []string) string {
	tails := map[string]bool{}
	tail, actionW := "", 0
	for i, dir := range dirs {
		actionW = max(actionW, len(rows[i].action))
		if dir != "" {
			tail = intoLayer(dir)
			tails[tail] = true
		}
	}
	if len(tails) < 2 {
		return tail
	}
	for i, dir := range dirs {
		if dir != "" {
			rows[i].action += strings.Repeat(" ", 3+actionW-len(rows[i].action)) + layerLabel(dir)
		}
	}
	return fmt.Sprintf(" into %d layers", len(tails))
}

// inputNote says an input comes from --input, and from a link's host or a file, never the link.
func inputNote(in build.PlannedInput) string {
	if in.File {
		return "input " + in.Name + " from --input (file)"
	}
	return "input " + in.Name + " from --input (link, host " + in.Host + ")"
}

// dependentsOf maps each step to the steps that wait for it. An installed step waits for nothing.
func dependentsOf(steps []build.PlannedStep) map[string][]string {
	dependents := map[string][]string{}
	for _, s := range steps {
		if s.Installed {
			continue
		}
		for _, d := range s.DependsOn {
			dependents[d] = append(dependents[d], s.Name)
		}
	}
	return dependents
}

// installedLine says an overlay is already installed, as what was typed when that differs, with its layer and the newer version on offer.
//   - A file outside the images directories is shown by its path.
func installedLine(s build.PlannedStep, pc planContext) string {
	name, note := s.Name, config.LayerNote(s.Path)
	if s.Path != "" && note == "" && filepath.Dir(s.Path) != pc.dir {
		return utils.WorkingPath(s.Path) + " already exists"
	}
	line := name + " is already installed"
	if from := pc.typed[name]; from != "" && from != name {
		line = from + " is already installed as " + name
	}
	if v := pc.newer[name]; v != "" {
		if note == "" {
			return line + " (newer: " + v + ")"
		}
		note = strings.TrimSuffix(note, ")") + ", newer: " + v + ")"
	}
	return line + note
}

// printNewerHint says how to install the newer version an installed line named.
func printNewerHint() {
	newerPending = false
	utils.PrintHint("a newer version exists; --latest installs it")
}

// planHeader is the count at the start of the plan's first line.
func planHeader(n int) string {
	noun := "overlays"
	if n == 1 {
		noun = "overlay"
	}
	return fmt.Sprintf("%s %d %s", utils.StyleTitle("Plan:"), n, noun)
}

// layerLabel is the layer of an images directory, such as "user layer". A directory in no layer is its path.
func layerLabel(dir string) string {
	if layer := config.LayerOfPath(dir); layer != config.LayerUnknown {
		return string(layer) + " layer"
	}
	return dir
}

// intoLayer names the layer of an images directory, as the tail of a header. A directory in no layer is named by its path.
func intoLayer(dir string) string {
	if layer := config.LayerOfPath(dir); layer != config.LayerUnknown {
		return fmt.Sprintf(" into the %s layer", layer)
	}
	return " into " + dir
}

// forNote names the first overlay that needs this one and counts the rest.
func forNote(dependents []string) string {
	if len(dependents) == 1 {
		return "for " + dependents[0]
	}
	return fmt.Sprintf("for %s +%d more", dependents[0], len(dependents)-1)
}

// printBuilt ends a real run that built, pulled or rebuilt overlays.
//   - One overlay has no count, since its build said that it is installed.
func printBuilt(built int) {
	if built > 1 {
		utils.PrintSuccess("%d overlays installed", built)
	}
	if newerPending {
		printNewerHint()
	}
}

// builtCount is how many of the steps a run will build, pull or rebuild.
func builtCount(steps []build.PlannedStep) int {
	n := 0
	for _, s := range steps {
		if !s.Installed {
			n++
		}
	}
	return n
}

// buildObject plans one build that runs by itself, outside a graph, and builds it unless this is a dry run.
func buildObject(ctx context.Context, bo *build.BuildObject) {
	if err := checkUpdate(bo.NameVersion(), bo.TargetOverlayPath()); err != nil {
		ExitWithError("%v", err)
	}
	steps := []build.PlannedStep{bo.PlannedStep(ctx)}
	if createDryRun {
		reportCreatePlan(steps)
		return
	}
	showPlan(steps)
	usage.Worked()
	if err := inPrefixFolder(func() error { return bo.Build(ctx, false) }); err != nil {
		exitOnBuildError(fmt.Errorf("%s: %w", bo.Label(), err))
	}
	printBuilt(builtCount(steps))
}

// jobsOf is how many scheduler jobs a graph submitted.
func jobsOf(graph *build.BuildGraph) int {
	if graph == nil || !scheduler.Enabled() {
		return 0
	}
	return len(graph.GetJobIDs())
}

// finishBuild ends a run that built through a graph: the closing line when every build ran here, else the exit code of submitted jobs.
func finishBuild(graph *build.BuildGraph, built int) {
	if jobsOf(graph) == 0 {
		printBuilt(built)
	}
	ExitIfJobsSubmitted(graph)
}

// installedStep is an overlay create found already installed under name.
func installedStep(name, path string) build.PlannedStep {
	step := build.PlannedStep{Name: name, Installed: true, Path: path}
	if rt, err := meta.ReadRuntime(path); err == nil {
		step.Type, step.Arch = rt.Type, rt.Platform.Arch
	}
	return step
}

// reportStep is a planned step as the steps document writes it.
func reportStep(s build.PlannedStep) report.Step {
	step := report.Step{
		Overlay:       report.Overlay{Name: s.Name, Type: s.Type, Arch: s.Arch},
		Equiv:         s.Equiv,
		DependsOn:     s.DependsOn,
		RequiresInput: s.RequiresInput,
		Location:      plannedLocation(s.Path, s.Installed),
	}
	for _, in := range s.Inputs {
		src := report.Input{Name: in.Name, Source: "link", Host: in.Host}
		if in.File {
			src.Source = "file"
		}
		step.Inputs = append(step.Inputs, src)
	}
	for _, d := range s.Deps {
		step.Deps = append(step.Deps, report.Dep{
			Overlay: report.Overlay{Name: d.Name, Type: d.Type}, Role: d.Role, Installed: d.Installed,
			Identity: d.Identity, Equiv: d.Equiv, Location: plannedLocation(d.Path, d.Installed),
		})
	}
	switch {
	case s.Installed:
		step.Action = report.ActionAdopt
	case s.Pull:
		step.Action = report.ActionFetch
		step.Endpoint, step.Digest, step.Identity = s.Endpoint, s.Digest, s.Identity
	default:
		step.Action = report.ActionBuild
		step.Runs = report.RunsLocal
		if s.InJob {
			step.Runs = report.RunsJob
		}
	}
	return step
}

// plannedLocation is where a step's overlay is or will be. Only an installed
// file has a size.
func plannedLocation(path string, installed bool) report.Location {
	if path == "" {
		return report.Location{}
	}
	loc := report.Location{Format: report.FormatOf(path), Path: path, Dir: filepath.Dir(path)}
	if layer := config.LayerOfPath(path); layer != config.LayerUnknown {
		loc.Layer = string(layer)
	}
	if info, err := os.Stat(path); installed && err == nil {
		loc.Size = info.Size()
	}
	return loc
}
