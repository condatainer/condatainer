package cmd

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/build"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/project/restore"
	"github.com/condatainer/condatainer/internal/report"
	"github.com/condatainer/condatainer/internal/runtime/usage"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/settings"
	"github.com/condatainer/condatainer/internal/store"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/choice"
	"github.com/spf13/cobra"
)

func newProjectRestoreCmd() *cobra.Command {
	var (
		jsonOutput    bool
		dryRun        bool
		noPrebuilt    bool
		keepBuildDeps bool
		replace       bool
		layer         string
		only          string
		inputs        []string
		usageFlag     bool
		wait          bool
	)
	cmd := &cobra.Command{
		Use:   "restore [overlays...]",
		Short: "Make the locked overlays available on this machine",
		Long: `Make the locked overlays available, by reusing, downloading, or rebuilding them.

Name pins, as ` + "`project list`" + ` shows them, to restore only those.

Where an overlay goes:
- A named pin is installed under its name. A path pin goes to its own path.
- One whose name another build holds is kept in the project, in cnt-lock/.
- If you cannot write cnt-lock/, it goes to the layer's store instead.
- -l chooses the layer for new ones. One installed in any layer is reused.
- A path that already holds a different file is left unless --replace.

How it is made:
- An overlay is downloaded only from a registry the lock records, else rebuilt.
- Rebuilds with scheduler directives are submitted as jobs. It then exits 3.
- A recipe's questions are asked first, or read from piped input.

An overlay that cannot be restored is skipped, and the command then fails.`,
		Example: `  condatainer project restore                   # Every pin
  condatainer project restore star/2.7.11b      # One pin and what it needs
  condatainer project restore -l user           # Install into your own layer
  condatainer project restore -l project        # Keep them in the project
  condatainer project restore --input crx=cellranger-9.0.1.tar.gz cellranger/9.0.1`,
		Args:         cobra.ArbitraryArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := projectRoot(!jsonOutput)
			if err != nil {
				return err
			}
			current, err := lock.Load(root)
			if err != nil {
				return err
			}
			pins, err := typedPins(root, current, args)
			if err != nil {
				return err
			}
			overrides, err := inputOverrides(cmd.Context(), inputs)
			if err != nil {
				return err
			}
			opts := restore.Options{
				SkipPrebuilt: noPrebuilt, KeepBuildDeps: keepBuildDeps,
				Replace: replace, Pins: pins, Only: only, Inputs: overrides, SubmitJobs: scheduler.Enabled(), Usage: usageFlag,
				Wait: wait,
			}
			switch {
			case layer == string(config.LayerProject):
				if !utils.CanWriteToExistingAncestor(filepath.Join(lock.ImagesPath(root), store.DirName)) {
					return fmt.Errorf("images directory is not writable: %s", lock.ImagesPath(root))
				}
				opts.Layer, opts.ImagesDir = config.LayerProject, lock.ImagesPath(root)
			case layer != "":
				if opts.Layer, err = config.ParseDataLayer(layer); err != nil {
					return err
				}
				if opts.ImagesDir, err = config.GetWritableImagesDirIn(opts.Layer); err != nil {
					return err
				}
			}
			if build.CanAsk() {
				opts.Ask = build.AskInputs
			}

			if dryRun {
				plan := restore.Compute(root, current, opts)
				restore.MarkJobs(cmd.Context(), root, plan, opts)
				return reportPlan(cmd, plan, restoreImagesDir(opts), keepBuildDeps, jsonOutput)
			}
			if !jsonOutput && !utils.QuietMode {
				opts.Show = func(plan *restore.Plan) {
					writeRestorePlan(cmd.OutOrStdout(), plan, restoreImagesDir(opts), keepBuildDeps)
				}
			}
			usage.Configure(usage.KindCreate, usageFlag)
			run, runErr := restore.Run(cmd.Context(), root, current, opts)
			if err := reportRestore(cmd, run, jsonOutput); err != nil {
				return err
			}
			if errors.Is(runErr, restore.ErrJobsSubmitted) {
				utils.PrintNote("%s. exiting with code %d", jobsSummary(run.Submitted), ExitCodeJobsSubmitted)
				exit(ExitCodeJobsSubmitted)
			}
			return runErr
		},
	}
	jsonFlag(cmd.Flags(), &jsonOutput)
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Show what would happen, without doing it")
	cmd.Flags().BoolVar(&noPrebuilt, "no-prebuilt", false,
		"Rebuild instead of downloading (a snapshot is still downloaded)")
	cmd.Flags().BoolVar(&keepBuildDeps, "keep-build-deps", false,
		"Keep the build dependencies of a rebuild")
	settings.AddSwitch(cmd.Flags(), "scheduler.submit_job", "no-submit", "false", settings.Usage("Disable job submission (rebuild locally)"))
	cmd.Flags().BoolVar(&wait, "wait", false, "Wait while another run makes the same overlay")
	cmd.Flags().BoolVar(&usageFlag, usage.Flag, false, "Print the wall time, CPU time and peak memory the restore used")
	cmd.Flags().StringArrayVar(&inputs, "input", nil, "Take an input from NAME=VALUE, a link or a file, and build from it (repeatable)")
	cmd.Flags().BoolVar(&replace, "replace", false,
		"Overwrite a project file that differs from its pin")
	choiceFlag(cmd, &layer, "layer", "l", restoreLayers, "Install new overlays into this layer", "")
	// Set by the job a submitted rebuild runs, so it produces exactly what it
	// was sent for. Nothing a person types.
	cmd.Flags().StringVar(&only, "only", "", "Restore one recorded overlay and its dependencies")
	_ = cmd.Flags().MarkHidden("only")
	return cmd
}

// restoreLayers are the layers restore installs into: those of every command, and the project's own.
var restoreLayers = append(slices.Clone(config.LayerChoices), choice.Option{Name: string(config.LayerProject), Short: "p"})

// typedPins reads the overlays typed to restore as the pin keys the lock holds, each once.
func typedPins(root string, current *lock.Lock, args []string) ([]string, error) {
	var pins []string
	for _, arg := range args {
		request, err := typedRequest(root, current, arg)
		if err != nil {
			return nil, err
		}
		if request, err = lock.CanonicalRequest(request); err != nil {
			return nil, err
		}
		if !slices.Contains(pins, request) {
			pins = append(pins, request)
		}
	}
	return pins, nil
}

// reportPlan prints a --dry-run plan and fails if it could not run.
func reportPlan(cmd *cobra.Command, plan *restore.Plan, dir string, keepBuildDeps, jsonOutput bool) error {
	switch {
	case jsonOutput:
		if err := writeRestore(cmd, plan, nil); err != nil {
			return err
		}
	case utils.QuietMode || !plan.Runnable():
		for _, problem := range plan.AllProblems() {
			utils.PrintError("%s", problem)
		}
	default:
		writeRestorePlan(cmd.OutOrStdout(), plan, dir, keepBuildDeps)
		fmt.Fprintln(cmd.OutOrStdout(), "Dry run: nothing was built, pulled or submitted.")
	}
	if !plan.Complete() {
		return fmt.Errorf("restore would not complete: %s", utils.Count(len(plan.AllProblems()), "problem"))
	}
	return nil
}

// restoreImagesDir is the images directory a restore installs a name pin into, or "".
func restoreImagesDir(opts restore.Options) string {
	if opts.ImagesDir != "" {
		return opts.ImagesDir
	}
	dir, err := config.GetWritableImagesDir()
	if err != nil {
		return ""
	}
	return dir
}

// writeRestorePlan writes every step of plan once, in the group that says what happens to it: installed, to install, skipped.
//   - An empty group is left out.
//   - dir is where a name pin is installed.
func writeRestorePlan(w io.Writer, plan *restore.Plan, dir string, keepBuildDeps bool) {
	labels, dependents := map[string]string{}, map[string][]string{}
	nameW := 0
	for _, step := range plan.Steps {
		name := restoreRowName(plan, step)
		nameW = max(nameW, len(name))
		if _, ok := labels[step.Artifact]; !ok {
			labels[step.Artifact] = name
		}
		if step.Action != restore.ActionBuild || step.Skipped() {
			continue
		}
		for _, dependency := range step.DependsOn {
			dependents[dependency] = append(dependents[dependency], name)
		}
	}

	var installed, install, skipped []planRow
	var into []string // per row of install, where it goes by name, else ""
	for _, step := range plan.Steps {
		row := planRow{name: restoreRowName(plan, step)}
		switch {
		case step.Skipped():
			row.action = strings.Join(step.Problems, "; ")
			if step.Cause != "" {
				row.action = "needs " + labels[step.Cause]
			}
			skipped = append(skipped, row)
		case step.Action == restore.ActionAdopt:
			// A path pin is named by where it is. Another one says which layer a run takes it from.
			if step.Destination == "" && config.LayerOfPath(step.Path) != config.LayerUnknown {
				row.action = layerLabel(step.Path)
			}
			if !step.Found.Empty() {
				row.notes = []string{utils.StyleWarning(fmt.Sprintf("(equivalent, not %s)", identityPrefix(step.Identity.Digest())))}
			}
			installed = append(installed, row)
		default:
			done := build.PlannedStep{Pull: step.Action == restore.ActionFetch, InJob: step.InJob}
			if done.Pull && len(step.Remotes) > 0 {
				done.Endpoint = step.Remotes[0].Repository
			}
			row.action = planAction(done, step.Replaces != "")
			if step.Action == restore.ActionCopy {
				row.action = "copy of " + step.Name
			}
			if step.Queued {
				row.action = "wait for its job"
			}
			row.notes = restoreNotes(step, dependents[step.Artifact], keepBuildDeps)
			switch {
			case step.Destination != "" || !step.Direct && !keepBuildDeps:
				into = append(into, "")
			case step.InProject:
				into = append(into, lock.ImagesPath(plan.Root))
			default:
				into = append(into, dir)
			}
			install = append(install, row)
		}
	}

	tail := nameLayers(install, into)
	groups := []struct {
		title, after string
		rows         []planRow
	}{{"Installed:", "", installed}, {"To install:", tail, install}, {"Skipped:", "", skipped}}
	gap := ""
	for _, group := range groups {
		if len(group.rows) == 0 {
			continue
		}
		fmt.Fprintf(w, "%s%s %d%s\n", gap, utils.StyleTitle(group.title), len(group.rows), group.after)
		for _, line := range planTable(group.rows, nameW) {
			fmt.Fprintln(w, line)
		}
		gap = "\n"
	}
}

// restoreRowName is a step as a plan row names it: the path of a path pin, else the overlay name.
func restoreRowName(plan *restore.Plan, step restore.Step) string {
	if step.Destination == "" {
		return step.Name
	}
	return utils.WorkingPath(filepath.Join(plan.Root, filepath.FromSlash(step.Destination)))
}

// restoreNotes is what a row to install says beyond its action. dependents are the rebuilds that open it.
func restoreNotes(step restore.Step, dependents []string, keepBuildDeps bool) []string {
	var notes []string
	if step.Destination != "" && step.Action != restore.ActionCopy &&
		filepath.Base(step.Destination) != image.EncodeArtifactName(step.Name)+filepath.Ext(step.Destination) {
		notes = append(notes, "named "+step.Name)
	}
	if !step.Direct {
		if len(dependents) > 0 {
			notes = append(notes, forNote(dependents))
		}
		if !keepBuildDeps {
			notes = append(notes, "not kept")
		}
	}
	if step.Action == restore.ActionBuild && step.RequiresInput && !step.Queued {
		notes = append(notes, "requires input")
	}
	if step.Replaces != "" {
		replaced := step.Replaces
		if strings.HasPrefix(replaced, "sha256:") {
			replaced = identityPrefix(replaced)
		}
		notes = append(notes, "replaces "+replaced)
	}
	return notes
}

// jobsSummary counts the jobs a restore waits on, apart as submitted by it and as already queued.
func jobsSummary(jobs []restore.Submitted) string {
	queued := 0
	for _, job := range jobs {
		if job.Queued {
			queued++
		}
	}
	switch submitted := len(jobs) - queued; {
	case queued == 0:
		return utils.Count(submitted, "scheduler job") + " submitted"
	case submitted == 0:
		return utils.Count(queued, "scheduler job") + " already queued"
	default:
		return fmt.Sprintf("%s submitted, %d already queued", utils.Count(submitted, "scheduler job"), queued)
	}
}

// reportRestore prints what a restore did. The run's own error is the exit
// status; this only explains it.
func reportRestore(cmd *cobra.Command, report *restore.Report, jsonOutput bool) error {
	if jsonOutput {
		return writeRestore(cmd, report.Plan, report)
	}
	installed := 0
	for _, result := range report.Results {
		if result.Outcome != restore.OutcomeAdopted && !result.Transient {
			installed++
		}
		// A copy is what its name pin has, which has said this already.
		if result.Outcome == restore.OutcomeCopied {
			continue
		}
		if !result.Found.Empty() {
			utils.PrintWarning("%s%s", result.Name, equivalentNote(result))
		}
		if result.PayloadDrift {
			utils.PrintWarning("%s rebuilt with the locked identity but different files: its recipe does not produce the same output twice",
				result.Name)
		}
	}
	for _, problem := range report.Problems {
		utils.PrintError("%s", problem)
	}
	for _, failure := range report.Failures {
		utils.PrintError("%s: %s", failure.Name, failure.Reason)
		for _, diff := range failure.Diffs {
			utils.PrintMessage("      %s", diff)
		}
	}
	// Blocked artifacts follow the failures and name the one cause, so a broken
	// dependency reads as one problem rather than as one per artifact above it.
	for _, blocked := range report.Blocked {
		utils.PrintWarning("%s: %s", blocked.Name, blockedReason(report.Plan, blocked.Cause))
	}
	for _, submitted := range report.Submitted {
		verb := "submitted as"
		if submitted.Queued {
			verb = "already queued as"
		}
		line := fmt.Sprintf("  %-8s %s %s job %s", "pending", utils.StyleName(submitted.Name), verb, submitted.JobID)
		if len(submitted.DependsOn) > 0 {
			line += fmt.Sprintf(" (after %s)", strings.Join(submitted.DependsOn, ", "))
		}
		utils.PrintMessage("%s", line)
		if submitted.Log != "" {
			utils.PrintMessage("           log: %s", submitted.Log)
		}
	}
	// A cancelled run reports no failure, and has not restored the project.
	if installed == 1 {
		utils.PrintSuccess("1 overlay installed")
	} else if installed > 1 {
		printBuilt(installed)
	} else if report.Complete() && cmd.Context().Err() == nil {
		utils.PrintSuccess("Every locked overlay is here")
	}
	return nil
}

// blockedReason says why a step over the artifact cause is not attempted, naming it as plan does.
func blockedReason(plan *restore.Plan, cause string) string {
	if plan != nil {
		for _, step := range plan.Steps {
			if step.Artifact == cause {
				cause = step.Name
			}
		}
	}
	return fmt.Sprintf("not attempted, it needs %s, which is not restored", cause)
}

// equivalentNote says an equivalent artifact stands in, and which inputs it was
// built from differently. Names only: the digests are in --json, and a line per
// input would bury a restore of many artifacts.
func equivalentNote(result restore.Result) string {
	note := fmt.Sprintf(" (equivalent, not %s", identityPrefix(result.Identity.Digest()))
	if fields := diffFields(result.Diffs); len(fields) > 0 {
		note += "; differs: " + strings.Join(fields, ", ")
	}
	return note + ")"
}

// diffFields names the inputs in compare's "field: want -> got" lines. The field
// itself holds colons (input:gtf, ph:gencode_version), so the split is on the
// colon-and-space that ends it.
func diffFields(diffs []string) []string {
	var out []string
	for _, diff := range diffs {
		field, _, _ := strings.Cut(diff, ": ")
		out = append(out, field)
	}
	return out
}

// writeRestore prints the steps document of a restore plan, or of the run that followed it.
func writeRestore(cmd *cobra.Command, plan *restore.Plan, run *restore.Report) error {
	return report.Write(cmd.OutOrStdout(), restoreDoc(plan, run))
}

// restoreDoc is a restore as the steps document: the plan, and with run the outcome of each step.
//   - A step the run never reached has outcome skipped, and no outcome at all when planning stopped the run.
//   - A step with no recorded result was built inside the job of the step that needs it.
func restoreDoc(plan *restore.Plan, run *restore.Report) *report.ProjectSteps {
	doc := &report.ProjectSteps{Root: plan.Root, Match: string(plan.Match),
		Steps: report.List[report.ProjectStep]{}, Problems: problemList(plan.AllProblems())}
	verified := plan.Verified()

	var results = map[stepAt]restore.Result{}
	var failures = map[stepAt]restore.Failure{}
	var blocked = map[stepAt]restore.Blocked{}
	var submitted = map[stepAt]restore.Submitted{}
	if run != nil {
		doc.Problems = problemList(run.Problems)
		for _, r := range run.Results {
			results[stepAt{r.Artifact, r.Destination}] = r
		}
		for _, f := range run.Failures {
			failures[stepAt{f.Artifact, f.Destination}] = f
		}
		for _, b := range run.Blocked {
			blocked[stepAt{b.Artifact, b.Destination}] = b
		}
		for _, s := range run.Submitted {
			submitted[stepAt{s.Artifact, s.Destination}] = s
		}
	}
	ran := run != nil && plan.Runnable()

	for _, s := range plan.Steps {
		id := stepAt{s.Artifact, s.Destination}
		step := restoreStep(s, verified)
		if run == nil && s.Action == restore.ActionBuild && !s.Skipped() {
			step.Runs = report.RunsLocal
			if s.InJob {
				step.Runs = report.RunsJob
			}
		}
		if s.Cause != "" {
			step.Cause, step.Reason = s.Cause, blockedReason(plan, s.Cause)
		}
		// The job that builds an artifact makes its copies too.
		if by, ok := submitted[stepAt{s.Artifact, ""}]; ok && s.Action == restore.ActionCopy && !s.Skipped() {
			submitted[id] = by
		}
		switch r, f, b, j := results[id], failures[id], blocked[id], submitted[id]; {
		case r.Artifact != "":
			step.Outcome = report.OutcomeDone
			step.Action = restoreAction(r.Outcome)
			step.Found, step.Diffs, step.PayloadDrift = r.Found, r.Diffs, r.PayloadDrift
			step.Transient = r.Transient
			step.Location = report.Location{}
			if !r.Transient {
				step.Location = plannedLocation(r.Path, true)
				step.Layout = r.Layout
			}
			if r.Outcome == restore.OutcomeBuilt {
				step.Runs = report.RunsLocal
			}
		case f.Artifact != "":
			step.Outcome, step.Error, step.Diffs, step.Rejected = report.OutcomeFailed, f.Reason, f.Diffs, f.Rejected
		case b.Artifact != "":
			step.Outcome, step.Cause = report.OutcomeSkipped, b.Cause
			step.Reason = blockedReason(plan, b.Cause)
		case j.Artifact != "":
			step.Outcome, step.JobID, step.Queued, step.WaitsFor = report.OutcomeSubmitted, j.JobID, j.Queued, j.DependsOn
			step.Runs = report.RunsJob
		case ran && len(s.Problems) > 0:
			step.Outcome = report.OutcomeSkipped
		case ran:
			step.Outcome = report.OutcomeSkipped
			step.Reason = "not reached"
			if s.Action == restore.ActionBuild && !s.Direct && len(run.Submitted) > 0 {
				step.Reason = "built by the job of the step that needs it"
			}
		}
		doc.Steps = append(doc.Steps, step)
	}
	return doc
}

// restoreStep is one planned step, before any outcome.
func restoreStep(s restore.Step, verified *lock.Verified) report.ProjectStep {
	step := report.ProjectStep{
		Step: report.Step{
			Overlay:       report.Overlay{Name: s.Name, Arch: s.Arch},
			Action:        restoreAction(s.Action),
			Identity:      s.Identity,
			DependsOn:     s.DependsOn,
			RequiresInput: s.RequiresInput,
			Location:      plannedLocation(s.Path, s.Path != ""),
		},
		Artifact: s.Artifact, Requests: s.Requests, Direct: s.Direct,
		Destination: s.Destination, Replaces: s.Replaces, Found: s.Found,
		StoreOnly: s.StoreOnly, Unbuildable: s.Unbuildable,
	}
	step.Reason = strings.Join(s.Problems, "; ")
	step.Layout = s.Layout
	if entry, ok := verified.Entries[s.Artifact]; ok {
		step.Type, step.Equiv = entry.Manifest.Type, entry.Equiv
	}
	for _, remote := range s.Remotes {
		step.Remotes = append(step.Remotes, report.Remote{Repository: remote.Repository, ManifestDigest: remote.ManifestDigest})
	}
	return step
}

// restoreAction names how a step makes its overlay available, from the plan or from what the run did.
func restoreAction[T ~string](action T) report.Action {
	switch string(action) {
	case string(restore.ActionFetch), string(restore.OutcomeFetched):
		return report.ActionFetch
	case string(restore.ActionBuild), string(restore.OutcomeBuilt):
		return report.ActionBuild
	case string(restore.ActionCopy), string(restore.OutcomeCopied):
		return report.ActionCopy
	case string(restore.ActionUnavailable):
		return report.ActionUnavailable
	}
	return report.ActionAdopt
}
