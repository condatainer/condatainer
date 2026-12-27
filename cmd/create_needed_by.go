package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/build"
	"github.com/condatainer/condatainer/internal/conda"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/report"
	"github.com/condatainer/condatainer/internal/runtime/container"
	"github.com/condatainer/condatainer/internal/runtime/runscript"
	"github.com/condatainer/condatainer/internal/runtime/usage"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/utils"
)

// neededByRefused lists the create flags that --needed-by does not take, with the flag as typed.
func neededByRefused() map[string]bool {
	return map[string]bool{
		"--name": createName != "", "--prefix": createPrefix != "", "--file": createFile != "",
		"--from": createFrom != "", "--desc": createDesc != "", "--store": createStore, "--update": createUpdate,
		"--latest": createLatest, "--input": len(createInputs) > 0,
	}
}

// checkNeededByFlags refuses the flags and arguments --needed-by cannot be used with.
func checkNeededByFlags(args []string) error {
	if len(args) == 0 {
		return errors.New("--needed-by needs a script or a directory")
	}
	for _, flag := range []string{"--name", "--prefix", "--file", "--from", "--desc", "--store", "--update", "--latest", "--input"} {
		if neededByRefused()[flag] {
			return fmt.Errorf("--needed-by cannot be used with %s", flag)
		}
	}
	return nil
}

// neededScripts expands the arguments to the scripts they name, each once, as absolute paths.
//   - A directory stands for the scripts in it and in its subdirectories. A file there that is not a script is skipped, and so is a build recipe, with a note.
//   - A file named as an argument must be a script, and must not be a build recipe. It may be a symlink.
func neededScripts(ctx context.Context, args []string) ([]string, error) {
	var scripts []string
	add := func(path string) error {
		abs, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		if !slices.Contains(scripts, abs) {
			scripts = append(scripts, abs)
		}
		return nil
	}
	for _, arg := range args {
		if err := utils.CheckPath(arg); err != nil {
			return nil, fmt.Errorf("script or directory %s %w", arg, err)
		}
		if !utils.DirExists(arg) {
			if err := requireNeededScript(arg); err != nil {
				return nil, err
			}
			if err := add(arg); err != nil {
				return nil, err
			}
			continue
		}
		found, err := scriptsInDir(ctx, arg)
		if err != nil {
			return nil, err
		}
		if len(found) == 0 {
			utils.PrintWarning("No scripts found in directory %s", arg)
		}
		for _, path := range found {
			if err := add(path); err != nil {
				return nil, err
			}
		}
	}
	return scripts, nil
}

// requireNeededScript refuses a named file that is not a script to run.
func requireNeededScript(path string) error {
	if strings.HasSuffix(path, ".sub") {
		return fmt.Errorf("%s is a submit file; give the script it runs", path)
	}
	if err := requireTextScript(path); err != nil {
		return err
	}
	if err := requireInterpreterLine(path); err != nil {
		return err
	}
	return requireNotBuildRecipe(path)
}

const (
	// manyScripts is the number of scripts in one directory above which the user is told the count.
	manyScripts = 50
	// manyFiles is the number of files after which the user is told that reading a directory takes a while.
	manyFiles = 10000
)

// scriptsInDir lists the scripts in dir and its subdirectories: the files whose first line is an interpreter line.
//   - A dot-directory is left out. So is a symlinked directory, with a note, since it can loop or lead far away.
//   - A build recipe is left out with a note, since a recipe often sits beside the overlay it builds.
//   - A file or a subdirectory that cannot be read and a broken link are left out with a warning.
func scriptsInDir(ctx context.Context, dir string) ([]string, error) {
	// WalkDir does not enter a root that is a symlink.
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, fmt.Errorf("failed to read directory %s: %w", dir, err)
	}
	var found []string
	files := 0
	err = filepath.WalkDir(root, func(walked string, entry fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if walked == root {
			return err
		}
		path := filepath.Join(dir, strings.TrimPrefix(walked, root))
		if err != nil {
			utils.PrintWarning("Skipping %s: %v", path, errors.Unwrap(err))
			return fs.SkipDir
		}
		if entry.IsDir() {
			if strings.HasPrefix(entry.Name(), ".") {
				return fs.SkipDir
			}
			return nil
		}
		if files++; files == manyFiles {
			utils.PrintNote("%s has many files, so reading it can take a while", dir)
		}
		info, err := os.Stat(path)
		if err != nil {
			utils.PrintWarning("Skipping %s: %v", path, errors.Unwrap(err))
			return nil
		}
		if info.IsDir() {
			utils.PrintNote("Skipping %s: a linked directory", path)
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if err := notation.CheckShebangFile(path); err != nil {
			if !errors.Is(err, notation.ErrShebang) {
				utils.PrintWarning("Skipping %s: %v", path, errors.Unwrap(err))
			}
			return nil
		}
		if err := requireNotBuildRecipe(path); err != nil {
			if strings.Contains(err.Error(), "build recipe") {
				utils.PrintNote("Skipping %s: a build recipe", path)
			}
			return nil
		}
		found = append(found, path)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to read directory %s: %w", dir, err)
	}
	if len(found) > manyScripts {
		utils.PrintNote("%s has %d scripts, subdirectories included", dir, len(found))
	}
	return found, nil
}

// refuseProjectScripts refuses the command when the standing project covers a script.
// A project pins exact identities, so it is installed by `project lock` and `project restore`, not by name.
func refuseProjectScripts(scripts []string) error {
	for _, script := range scripts {
		if !projectCoversScript(script) {
			continue
		}
		standing, err := standingProjectHere()
		if err != nil || standing == nil {
			return err
		}
		return fmt.Errorf("%s belongs to the project at %s, which pins exact identities\n"+
			"run `condatainer project lock --project %s`, then `condatainer project restore --project %s`, or give --no-project",
			script, standing.Root, standing.Root, standing.Root)
	}
	return nil
}

// neededKey is how a request of the script in scriptDir is told apart from another: an overlay file by the path it means, a name by its normalized form.
func neededKey(value, scriptDir string) (key, request string) {
	if module.IsPathDep(value) {
		path := neededPath(value, scriptDir)
		return path, path
	}
	if dep, err := module.ParseDep(value); err == nil {
		return dep.String(), dep.String()
	}
	name := module.Normalize(value)
	return name, name
}

// neededPath is the overlay file a script's value means: the one a run finds, beside the script and then in the current directory.
//   - A file in neither is built, beside the first of the two that has its source. With no source it is the script folder's.
func neededPath(value, scriptDir string) string {
	path, found := project.FindFile(value, scriptDir, "")
	if found || findSiblingSourceFile(path) != "" {
		return path
	}
	if here, _ := project.FindFile(value, "", ""); findSiblingSourceFile(here) != "" {
		return here
	}
	return path
}

// neededOverlays is every overlay the scripts declare, once, with where each stands.
//   - A #DEP: is read by the rule a run mounts it by.
//   - A #SLOT: lists its default and every choice. One no #DEP: names is read by the rule a run binds a slot by.
//   - A relative overlay file is looked for beside its script, then in the current directory, as a run looks.
func neededOverlays(ctx context.Context, scripts []string) ([]scriptDep, error) {
	var depValues, slotValues []string
	seenDep, seenSlot := map[string]bool{}, map[string]bool{}
	headers := make([]runscript.Header, len(scripts))
	for i, script := range scripts {
		header, err := runscript.ReadMounts(displayPath(script))
		if err != nil {
			return nil, err
		}
		headers[i] = header
		for _, value := range header.DepValues() {
			if key, request := neededKey(value, filepath.Dir(script)); !seenDep[key] {
				seenDep[key] = true
				depValues = append(depValues, request)
			}
		}
	}
	for i, header := range headers {
		for _, decl := range header.Slots {
			for _, value := range decl.Declarations() {
				if key, request := neededKey(value, filepath.Dir(scripts[i])); !seenDep[key] && !seenSlot[key] {
					seenSlot[key] = true
					slotValues = append(slotValues, request)
				}
			}
		}
	}

	var wanted []scriptDep
	if len(depValues) > 0 {
		resolved, _, err := scriptDeps(ctx, depValues, "")
		if err != nil {
			return nil, err
		}
		wanted = append(wanted, resolved...)
	}
	if len(slotValues) > 0 {
		resolved, err := slotOverlayStates(ctx, slotValues)
		if err != nil {
			return nil, err
		}
		wanted = append(wanted, resolved...)
	}
	return wanted, nil
}

// slotOverlayStates says where each overlay a slot lists stands, by the rule a run binds a slot by.
func slotOverlayStates(ctx context.Context, requests []string) ([]scriptDep, error) {
	parsed := make([]lock.Request, len(requests))
	var outside *project.Standing
	for i, value := range requests {
		request, reason := outside.Declare(value, "", "")
		if reason != "" {
			return nil, fmt.Errorf("%s: %s", value, reason)
		}
		parsed[i] = request
	}
	mounts, _, err := resolveSlotMounts(ctx, parsed, nil)
	if err != nil {
		return nil, err
	}
	if len(mounts) != len(requests) {
		return nil, fmt.Errorf("resolved %d of %d slot overlays", len(mounts), len(requests))
	}
	out := make([]scriptDep, len(requests))
	for i, m := range mounts {
		d := scriptDep{Request: requests[i], Path: requests[i]}
		switch {
		case !slotMountMissing(m):
			d.Path, d.Name = m.Path, m.Name
		case d.IsFile():
			d.State = depMissingFile
		default:
			d.State = depMissingName
		}
		out[i] = d
	}
	return out, nil
}

// neededFile is a missing overlay file and the source file beside it that builds it.
type neededFile struct {
	Overlay, Source string
	// Steps are the file's own plan, its dependencies and then itself. A Conda file has none.
	Steps []build.PlannedStep
}

// neededRefusal is an overlay that cannot be installed, and why.
type neededRefusal struct{ Request, Reason string }

// neededPlan sorts what the scripts need by what is done about it.
type neededPlan struct {
	Installed []scriptDep
	Files     []neededFile
	// Names are the missing names to create, expanded to concrete modules.
	Names []string
	// Resolved maps each missing name as declared to the module that is created for it.
	Resolved map[string]string
	Refused  []neededRefusal
}

// classifyNeeded decides what each missing overlay needs, and refuses the ones that cannot be installed.
func classifyNeeded(ctx context.Context, wanted []scriptDep) neededPlan {
	plan := neededPlan{Resolved: map[string]string{}}
	for _, d := range wanted {
		switch {
		case !d.Missing():
			plan.Installed = append(plan.Installed, d)
		case d.IsFile():
			source, reason := neededFileSource(d.Request)
			if reason != "" {
				plan.Refused = append(plan.Refused, neededRefusal{d.Request, reason})
			} else {
				plan.Files = append(plan.Files, neededFile{Overlay: d.Request, Source: source})
			}
		default:
			name, reason := neededName(ctx, d.Request)
			switch {
			case reason != "":
				plan.Refused = append(plan.Refused, neededRefusal{d.Request, reason})
			default:
				plan.Resolved[d.Request] = name
				if !slices.Contains(plan.Names, name) {
					plan.Names = append(plan.Names, name)
				}
			}
		}
	}
	return plan
}

// neededFileSource is the source file that builds a missing overlay file, or why it cannot be built.
//   - Only a .sqf is built, since a build writes <prefix>.sqf.
//   - A file that is there but cannot be used is not missing, so nothing is built over it.
func neededFileSource(overlay string) (source, reason string) {
	if err := utils.CheckFile(overlay); err != nil && !errors.Is(err, utils.ErrFileNotFound) {
		return "", err.Error()
	}
	if err := container.CheckFormat(overlay); err != nil {
		return "", err.Error()
	}
	if err := container.CheckOverlayPath(overlay); err != nil {
		return "", container.ErrOverlayPath.Error()
	}
	ext := strings.ToLower(filepath.Ext(overlay))
	switch {
	case ext == ".sqf":
	case utils.IsImg(overlay):
		return "", "an environment overlay is made, not built; use `condatainer overlay create`"
	case utils.IsSif(overlay):
		return "", "a .sif is pulled or built with Apptainer"
	default:
		return "", "only a .sqf is built; name it " + strings.TrimSuffix(overlay, filepath.Ext(overlay)) + ".sqf"
	}
	if source = findSiblingSourceFile(overlay); source != "" {
		return source, ""
	}
	reason = "no source file (.yml, .yaml, .txt, .def or .sh) beside it"
	if txt := strings.TrimSuffix(overlay, filepath.Ext(overlay)) + ".txt"; utils.FileExists(txt) {
		reason += fmt.Sprintf("; %s has no @EXPLICIT line", filepath.Base(txt))
	}
	return "", reason
}

// findSiblingSourceFile is the first source file with the base name of an overlay, in the order .yml, .yaml, .txt, .def, .sh.
//   - A .txt counts only as an explicit Conda spec, since a plain list cannot be told from notes.
//   - A .sh counts only as a build recipe, since a script that never expands $CNT_BUILD_PREFIX writes no payload.
func findSiblingSourceFile(overlayPath string) string {
	base := strings.TrimSuffix(overlayPath, filepath.Ext(overlayPath))
	for _, ext := range []string{".yml", ".yaml", ".txt", ".def", ".sh"} {
		path := base + ext
		if !utils.FileExists(path) {
			continue
		}
		if ext == ".txt" || ext == ".sh" {
			text, err := os.ReadFile(path)
			if err != nil || (ext == ".txt" && !conda.IsExplicit(text)) || (ext == ".sh" && !lock.IsBuildRecipe(text)) {
				continue
			}
		}
		return path
	}
	return ""
}

// neededName expands a missing name to the module create builds, as `create <name>` does.
//   - A template family names no module, so it is refused and a variant is asked for.
func neededName(ctx context.Context, request string) (name, reason string) {
	if dep, err := module.ParseDep(request); err == nil && (dep.Ranged() || dep.Type != "") {
		cat, err := config.OpenCatalog(ctx)
		if err != nil {
			return "", err.Error()
		}
		if name, err = build.ReleaseFor(ctx, cat, projectDefaultDistro(), dep); err != nil {
			return "", err.Error()
		}
		return name, ""
	}
	name, _, err := solveCreateName(ctx, request)
	if err != nil {
		return "", err.Error()
	}
	if cat, err := config.OpenCatalog(ctx); err == nil {
		if m, found, err := cat.Lookup(ctx, name); err == nil && found && m.Entry.IsTemplate && len(m.Vars) == 0 {
			return "", fmt.Sprintf("%s is a template; name one variant, as `condatainer avail -e %s` lists them", name, name)
		}
	}
	return name, ""
}

// planNeededNames plans the missing names as `create` builds them, and refuses a name that cannot be planned.
//   - The names share one graph. When that fails, each is planned alone to find the ones to refuse.
func planNeededNames(ctx context.Context, names []string) (steps []build.PlannedStep, kept []string, refused []neededRefusal, err error) {
	ctx = build.PlanOnly(ctx)
	imagesDir, err := writableImagesDirFor(createLayer)
	if err != nil {
		return nil, nil, nil, err
	}
	createPlanDir = imagesDir
	var objects []*build.BuildObject
	for _, name := range names {
		bo, err := build.NewBuildObject(ctx, name, false, imagesDir, false)
		if err != nil {
			refused = append(refused, neededRefusal{name, err.Error()})
			continue
		}
		objects = append(objects, bo)
		kept = append(kept, name)
	}
	if len(objects) == 0 {
		return nil, nil, refused, nil
	}
	graph, err := build.NewBuildGraph(ctx, objects, imagesDir, scheduler.Enabled(), false)
	if err != nil {
		rest, bad := plannableNames(ctx, kept, imagesDir)
		if len(bad) == 0 || ctx.Err() != nil {
			return nil, nil, nil, fmt.Errorf("failed to create build graph: %w", err)
		}
		steps, kept, again, err := planNeededNames(ctx, rest)
		return steps, kept, slices.Concat(refused, bad, again), err
	}
	graph.SetJobFlags(createJobFlags())
	return graph.Plan(), kept, refused, nil
}

// plannableNames splits names into those that can be planned alone and those that cannot, with why.
func plannableNames(ctx context.Context, names []string, imagesDir string) (rest []string, refused []neededRefusal) {
	for _, name := range names {
		bo, err := build.NewBuildObject(ctx, name, false, imagesDir, false)
		if err == nil {
			_, err = build.NewBuildGraph(ctx, []*build.BuildObject{bo}, imagesDir, scheduler.Enabled(), false)
		}
		if err != nil {
			refused = append(refused, neededRefusal{name, err.Error()})
			continue
		}
		rest = append(rest, name)
	}
	return rest, refused
}

// planNeededFiles plans each file overlay as it is built, and refuses one that cannot be planned.
func planNeededFiles(ctx context.Context, files []neededFile) (kept []neededFile, refused []neededRefusal) {
	ctx = build.PlanOnly(ctx)
	for _, f := range files {
		if !utils.IsCondaFile(f.Source) {
			graph, err := neededFileGraph(ctx, f)
			if err != nil {
				refused = append(refused, neededRefusal{f.Overlay, err.Error()})
				continue
			}
			f.Steps = graph.Plan()
		}
		kept = append(kept, f)
	}
	return kept, refused
}

// ownStep is the step that builds the file itself, or the zero step.
func (f neededFile) ownStep() build.PlannedStep {
	if len(f.Steps) == 0 {
		return build.PlannedStep{}
	}
	return f.Steps[len(f.Steps)-1]
}

// name is what the file builds: what its source declares, else its base name.
func (f neededFile) name() string {
	if name := f.ownStep().Name; name != "" {
		return name
	}
	return strings.TrimSuffix(filepath.Base(f.Overlay), filepath.Ext(f.Overlay))
}

// missingDeps are what building the file installs first, leaving out the names in seen and adding the rest to it.
func (f neededFile) missingDeps(seen map[string]bool) []build.PlannedStep {
	var deps []build.PlannedStep
	for i := 0; i+1 < len(f.Steps); i++ {
		if s := f.Steps[i]; !s.Installed && !seen[s.Name] {
			seen[s.Name] = true
			deps = append(deps, s)
		}
	}
	return deps
}

// neededFileStep is the step that builds one missing overlay file.
func neededFileStep(f neededFile) report.Step {
	own := f.ownStep()
	step := report.Step{
		Overlay:   report.Overlay{Name: f.name()},
		DependsOn: own.DependsOn,
		Location:  plannedLocation(f.Overlay, false),
		Action:    report.ActionBuild,
		Runs:      report.RunsLocal,
	}
	if own.InJob {
		step.Runs = report.RunsJob
	}
	return step
}

// neededRefusalStep is the step of an overlay that cannot be installed.
func neededRefusalStep(r neededRefusal) report.Step {
	step := report.Step{Action: report.ActionUnavailable, Reason: r.Reason}
	if module.IsPathDep(r.Request) {
		step.Location = plannedLocation(r.Request, false)
	} else {
		step.Name = r.Request
	}
	return step
}

// scriptNeed is one overlay a script declares, and the slot that lists it when no #DEP: does.
type scriptNeed struct{ Request, Slot string }

// scriptNeeds is what one script declares, in the order it declares it.
type scriptNeeds struct {
	Script string
	Needs  []scriptNeed
}

// scriptNeedsOf lists what each script declares: its #DEP: values, then the overlays its slots list.
func scriptNeedsOf(scripts []string) ([]scriptNeeds, error) {
	out := make([]scriptNeeds, 0, len(scripts))
	for _, script := range scripts {
		entry := scriptNeeds{Script: script}
		seen := map[string]bool{}
		header, err := runscript.ReadMounts(displayPath(script))
		if err != nil {
			return nil, err
		}
		for _, value := range header.DepValues() {
			if key, request := neededKey(value, filepath.Dir(script)); !seen[key] {
				seen[key] = true
				entry.Needs = append(entry.Needs, scriptNeed{Request: request})
			}
		}
		for _, decl := range header.Slots {
			for _, value := range decl.Declarations() {
				key, request := neededKey(value, filepath.Dir(script))
				if seen[key] {
					continue
				}
				seen[key] = true
				note := "slot " + decl.Name
				if listed, _, _ := strings.Cut(value, " type="); listed == decl.Default {
					note += ", default"
				}
				entry.Needs = append(entry.Needs, scriptNeed{Request: request, Slot: note})
			}
		}
		out = append(out, entry)
	}
	return out, nil
}

// needLine is how one declared overlay stands: ✓ when it is installed, else ✗ and what is done about it.
type needLine struct {
	Installed bool
	// Name is the overlay an installed request resolved to.
	Name   string
	Detail string
}

// lineOf says how a declared overlay stands in the plan.
func (p neededPlan) lineOf(request string) needLine {
	for _, d := range p.Installed {
		if d.Request == request {
			return needLine{Installed: true, Name: d.Name}
		}
	}
	for _, f := range p.Files {
		if f.Overlay == request {
			return needLine{Detail: "build from " + filepath.Base(f.Source)}
		}
	}
	name, resolved := p.Resolved[request]
	for _, r := range p.Refused {
		if r.Request == request || (resolved && r.Request == name) {
			return needLine{Detail: r.Reason}
		}
	}
	switch {
	case !resolved:
		return needLine{}
	case name == request:
		return needLine{Detail: "install"}
	}
	return needLine{Detail: "install as " + name}
}

// writeNeeded lists what each script declares and how each overlay stands.
func writeNeeded(w io.Writer, needs []scriptNeeds, plan neededPlan) {
	for _, sn := range needs {
		fmt.Fprintln(w, displayPath(sn.Script))
		if len(sn.Needs) == 0 {
			fmt.Fprintln(w, "  nothing to install")
			continue
		}
		shown := make([]string, len(sn.Needs))
		width := 0
		for i, n := range sn.Needs {
			shown[i] = n.Request
			if module.IsPathDep(n.Request) {
				shown[i] = utils.WorkingPath(n.Request)
			}
			width = max(width, len(shown[i]))
		}
		for i, n := range sn.Needs {
			l := plan.lineOf(n.Request)
			if l.Installed {
				line := shown[i]
				if l.Name != "" && l.Name != n.Request && !module.IsPathDep(n.Request) {
					line += " → " + l.Name
				}
				fmt.Fprintf(w, "  %s %s\n", utils.StyleSuccess("✓"), line)
				continue
			}
			line := fmt.Sprintf("  %s %s", utils.StyleError("✗"), shown[i])
			if l.Detail != "" {
				detail := l.Detail
				if n.Slot != "" {
					detail += " (" + n.Slot + ")"
				}
				line += strings.Repeat(" ", 3+width-len(shown[i])) + detail
			}
			fmt.Fprintln(w, line)
		}
	}
}

// neededSteps are the steps of the plan block: each file after what it installs first, then what the graph planned for the names.
//   - A file is built where its source is, so it is shown by its path, with the source it is built from.
//   - An overlay that two of them need is listed once.
func neededSteps(plan neededPlan, planned []build.PlannedStep) ([]build.PlannedStep, planContext) {
	pc := planContext{typed: map[string]string{}, dir: createPlanDir, from: map[string]string{}}
	var steps []build.PlannedStep
	seen := map[string]bool{}
	for _, f := range plan.Files {
		name, own := f.name(), f.ownStep()
		steps = append(steps, f.missingDeps(seen)...)
		steps = append(steps, build.PlannedStep{
			Name: name, Path: f.Overlay,
			DependsOn: own.DependsOn, InJob: own.InJob, RequiresInput: own.RequiresInput,
		})
		pc.typed[name] = name
		pc.from[f.Overlay] = filepath.Base(f.Source)
	}
	for _, name := range plan.Names {
		pc.typed[name] = name
	}
	for _, s := range planned {
		if !seen[s.Name] {
			steps = append(steps, s)
		}
	}
	return steps, pc
}

// writeNeededPlan prints the script blocks and, when something is to be installed, the plan block.
func writeNeededPlan(w io.Writer, needs []scriptNeeds, plan neededPlan, planned []build.PlannedStep, dryRun bool) {
	writeNeeded(w, needs, plan)
	steps, pc := neededSteps(plan, planned)
	if installed, block, _ := planLines(steps, pc); len(installed)+len(block) > 0 {
		fmt.Fprintln(w)
	}
	writePlan(w, steps, pc, dryRun)
}

// neededFileGraph plans one file overlay from the build source beside it, as `create -f <source> -p <overlay>` does.
//   - What the source declares installs where the scripts' names do.
//   - The file's job takes no --layer, and the jobs for what it declares take the one typed.
func neededFileGraph(ctx context.Context, f neededFile) (*build.BuildGraph, error) {
	absPrefix := strings.TrimSuffix(f.Overlay, filepath.Ext(f.Overlay))
	outputDir := filepath.Dir(absPrefix)

	bo, err := build.FromExternalSource(ctx, absPrefix, f.Source, strings.HasSuffix(f.Source, ".def"), outputDir, false)
	if err != nil {
		return nil, err
	}
	bo.SetJobArgs(prefixJobArgs(absPrefix, f.Source))
	depsDir := outputDir
	if len(bo.Dependencies()) > 0 {
		if depsDir, err = writableImagesDirFor(createLayer); err != nil {
			return nil, err
		}
	}
	graph, err := build.NewBuildGraph(ctx, []*build.BuildObject{bo}, depsDir, scheduler.Enabled(), false)
	if err != nil {
		return nil, err
	}
	graph.SetJobFlags(createJobFlagsFor(""))
	graph.SetDependencyJobFlags(createJobFlags())
	return graph, nil
}

// buildNeededFile builds one missing overlay file from the source beside it, after what the source declares.
//   - It returns the graph when a scheduler may have been given jobs.
func buildNeededFile(ctx context.Context, f neededFile) (*build.BuildGraph, error) {
	if utils.IsCondaFile(f.Source) {
		absPrefix := strings.TrimSuffix(f.Overlay, filepath.Ext(f.Overlay))
		bo, err := build.NewCondaObjectWithSource(filepath.Base(absPrefix), f.Source, filepath.Dir(absPrefix), false)
		if err != nil {
			return nil, err
		}
		usage.Worked()
		if err := bo.Build(ctx, false); err != nil {
			return nil, fmt.Errorf("%s: %w", bo.Label(), err)
		}
		return nil, nil
	}
	graph, err := neededFileGraph(ctx, f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", utils.WorkingPath(f.Overlay), err)
	}
	return graph, graph.Run(ctx)
}

// runCreateNeededBy installs what the scripts in args declare.
//   - It shows what each script declares and the plan, asks before installing, and builds the files before the names.
//   - It exits 3 when build jobs were submitted, else 1 when an overlay could not be installed.
func runCreateNeededBy(ctx context.Context, args []string) {
	scripts, err := neededScripts(ctx, args)
	if errors.Is(err, context.Canceled) {
		exit(ExitCodeError)
	}
	if err != nil {
		ExitWithError("%v", err)
	}
	if len(scripts) == 0 {
		return
	}
	if err := refuseProjectScripts(scripts); err != nil {
		ExitWithError("%v", err)
	}
	wanted, err := neededOverlays(ctx, scripts)
	if err != nil {
		ExitWithError("%v", err)
	}
	if len(wanted) == 0 {
		utils.PrintMessage("No dependencies found.")
		return
	}
	needs, err := scriptNeedsOf(scripts)
	if err != nil {
		ExitWithError("%v", err)
	}

	plan := classifyNeeded(ctx, wanted)
	planned, kept, refused, err := planNeededNames(ctx, plan.Names)
	if err != nil {
		ExitWithError("%v", err)
	}
	plan.Names = kept
	plan.Refused = append(plan.Refused, refused...)
	plan.Files, refused = planNeededFiles(ctx, plan.Files)
	plan.Refused = append(plan.Refused, refused...)

	if createDryRun {
		if createJSON {
			reportNeededPlan(needs, plan, planned)
		} else if !utils.QuietMode {
			writeNeededPlan(os.Stdout, needs, plan, planned, true)
		}
		if len(plan.Refused) > 0 {
			exit(ExitCodeError)
		}
		return
	}

	steps, _ := neededSteps(plan, planned)
	pending := builtCount(steps)
	asking := pending > 0 && !utils.ShouldAnswerYes()
	if !utils.QuietMode || asking {
		writeNeededPlan(os.Stdout, needs, plan, planned, false)
	}
	if pending == 0 {
		if len(plan.Refused) > 0 {
			exit(ExitCodeError)
		}
		utils.PrintSuccess("Everything the scripts need is installed.")
		return
	}
	if asking && !utils.ConfirmDefaultYes(ctx, os.Stderr, fmt.Sprintf("Install %s? [Y/n]: ", utils.Count(pending, "overlay"))) {
		utils.PrintMessage("Nothing was installed.")
		if len(plan.Refused) > 0 {
			exit(ExitCodeError)
		}
		return
	}

	failed, built := len(plan.Refused) > 0, 0
	// A job two graphs wait for is one job.
	jobs, installed := map[string]bool{}, map[string]bool{}
	record := func(graph *build.BuildGraph) {
		if jobsOf(graph) == 0 {
			return
		}
		for _, id := range graph.GetJobIDs() {
			jobs[id] = true
		}
	}
	for _, f := range plan.Files {
		graph, err := buildNeededFile(ctx, f)
		record(graph)
		if err == nil {
			if jobsOf(graph) == 0 {
				built += len(f.missingDeps(installed)) + 1
			}
			continue
		}
		if ctx.Err() != nil || errors.Is(err, build.ErrBuildCancelled) {
			exitOnBuildError(err)
		}
		utils.PrintError("Build failed: %v", err)
		failed = true
	}
	if len(plan.Names) > 0 {
		planShown = true
		graph, n := buildPackages(ctx, plan.Names)
		record(graph)
		built += n
	}
	switch {
	case len(jobs) > 0:
		utils.PrintNote("%s submitted; exiting with code %d", utils.Count(len(jobs), "scheduler job"), ExitCodeJobsSubmitted)
		exit(ExitCodeJobsSubmitted)
	case failed:
		exit(ExitCodeError)
	}
	printBuilt(built)
}

// reportNeededPlan ends a dry run with --json: the steps of every overlay as a document.
//   - A step names the scripts that declare it, and the steps that need it.
func reportNeededPlan(needs []scriptNeeds, plan neededPlan, planned []build.PlannedStep) {
	doc := &report.Steps{Steps: report.List[report.Step]{}}
	wantedBy := func(match func(request string) bool) []string {
		var scripts []string
		for _, sn := range needs {
			for _, n := range sn.Needs {
				if match(n.Request) {
					scripts = append(scripts, displayPath(sn.Script))
					break
				}
			}
		}
		return scripts
	}
	for _, d := range plan.Installed {
		step := reportStep(installedStep(d.Request, d.Path))
		step.Scripts = wantedBy(func(r string) bool { return r == d.Request })
		doc.Steps = append(doc.Steps, step)
	}
	steps, _ := neededSteps(plan, planned)
	dependents := dependentsOf(steps)
	add := func(p build.PlannedStep) {
		step := reportStep(p)
		step.Dependents = dependents[p.Name]
		step.Scripts = wantedBy(func(r string) bool { return plan.Resolved[r] == p.Name })
		doc.Steps = append(doc.Steps, step)
	}
	seen := map[string]bool{}
	for _, f := range plan.Files {
		for _, p := range f.missingDeps(seen) {
			add(p)
		}
		step := neededFileStep(f)
		step.Scripts = wantedBy(func(r string) bool { return r == f.Overlay })
		doc.Steps = append(doc.Steps, step)
	}
	for _, p := range planned {
		if !seen[p.Name] {
			add(p)
		}
	}
	for _, r := range plan.Refused {
		step := neededRefusalStep(r)
		step.Scripts = wantedBy(func(request string) bool { return request == r.Request || plan.Resolved[request] == r.Request })
		doc.Steps = append(doc.Steps, step)
	}
	if err := report.Write(os.Stdout, doc); err != nil {
		ExitWithError("%v", err)
	}
}
