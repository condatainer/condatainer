package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	osexec "os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/image/sif"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/runtime/container"
	execpkg "github.com/condatainer/condatainer/internal/runtime/exec"
	"github.com/condatainer/condatainer/internal/runtime/hostrun"
	"github.com/condatainer/condatainer/internal/runtime/mount"
	"github.com/condatainer/condatainer/internal/runtime/runscript"
	"github.com/condatainer/condatainer/internal/runtime/usage"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
	"github.com/condatainer/condatainer/internal/scheduler/jobrequest"
	"github.com/condatainer/condatainer/internal/scheduler/jobscript"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/settings"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

var (
	runWritableImg bool
	// runBaseImage holds the resolved default root once ensureRootBaseImage has
	// run; "" until then, and always "" if the run's own overlays supply a root.
	runBaseImage    string
	runEnvSettings  []string
	runSlots        []string
	runBindPaths    []string
	runFakeroot     bool
	runStdout       string
	runStderr       string
	runAfterOK      []string
	runAfterNotOK   []string
	runAfterAny     []string
	runCPU          int
	runMem          string
	runTime         string
	runGPU          string
	runRanks        int
	runNodes        int
	runAccount      string
	runPartition    string
	runExcludeNodes []string
	runDryRun       bool
	runSubmit       bool
	runSubmitOn     string
	runArray        string
	runArrayLimit   int
	runName         string
	runUsage        bool
	runProjectDir   string
)

// runFlagUse is what a run flag is for, which decides its help section, whether a submitted job repeats it, and what it does when no job is submitted.
type runFlagUse int

const (
	// runFlagContainer sets up the container. A submitted job repeats it.
	runFlagContainer runFlagUse = iota
	// runFlagNeedsJob is refused when no job is submitted.
	runFlagNeedsJob
	// runFlagJobOnly is ignored with a warning when no job is submitted.
	runFlagJobOnly
	// runFlagResource also sizes a local run. In a job it is ignored with a warning.
	runFlagResource
	// runFlagControl decides how the run starts.
	runFlagControl
)

// runFlagUses says what every run flag is for.
//   - A new run flag must be listed here, and TestEveryRunFlagHasAUse fails until it is.
//   - Help lists the container flags under "Container Flags:" and all others under "Job Flags:".
var runFlagUses = map[string]runFlagUse{
	"writable": runFlagContainer, "fakeroot": runFlagContainer, "env": runFlagContainer,
	"slot": runFlagContainer, "bind": runFlagContainer, usage.Flag: runFlagContainer,
	"project": runFlagContainer, "no-project": runFlagContainer,

	"array": runFlagNeedsJob, "afterok": runFlagNeedsJob, "afternotok": runFlagNeedsJob, "afterany": runFlagNeedsJob,

	"output": runFlagJobOnly, "error": runFlagJobOnly, "name": runFlagJobOnly, "time": runFlagJobOnly,
	"account": runFlagJobOnly, "partition": runFlagJobOnly, "exclude-nodes": runFlagJobOnly, "array-limit": runFlagJobOnly,

	"nrank": runFlagJobOnly, "nnode": runFlagJobOnly,

	"cpu": runFlagResource, "mem": runFlagResource, "gpu": runFlagResource,

	"dry-run": runFlagControl, "submit": runFlagControl, "no-submit": runFlagControl, "submit-on": runFlagControl,
}

// typedRunFlags lists the flags of the given uses that were typed, as --name.
func typedRunFlags(fs *pflag.FlagSet, uses ...runFlagUse) []string {
	var typed []string
	fs.Visit(func(fl *pflag.Flag) {
		if use, ok := runFlagUses[fl.Name]; ok && slices.Contains(uses, use) {
			typed = append(typed, "--"+fl.Name)
		}
	})
	return typed
}

// ignoredRunFlags lists the typed flags that have no effect because no job is submitted.
//   - A job keeps the resources it was given, so the resource flags are among them there.
func ignoredRunFlags(fs *pflag.FlagSet, specs *model.ScriptSpecs) []string {
	switch {
	case willSubmitRun(specs):
		return nil
	case jobKeepsResources():
		return typedRunFlags(fs, runFlagJobOnly, runFlagResource)
	}
	return typedRunFlags(fs, runFlagJobOnly)
}

// warnIgnoredRunFlags says which typed flags have no effect because no job is submitted.
func warnIgnoredRunFlags(fs *pflag.FlagSet, specs *model.ScriptSpecs) {
	if ignored := ignoredRunFlags(fs, specs); len(ignored) > 0 {
		utils.PrintWarning("Ignored, since no job is submitted: %s", strings.Join(ignored, ", "))
	}
}

// Reasons a combination of flags is refused. --submit never falls back to a local run.
var (
	errSubmitWithNoSubmit   = errors.New("--submit and --no-submit cannot be used together")
	errSubmitNoScheduler    = errors.New("--submit cannot submit a job")
	errArrayLimitNeedsArray = errors.New("--array-limit needs --array")
	errArrayLimitNegative   = errors.New("--array-limit must be 0 or more")
	errSubmitOnNeedsSubmit  = errors.New("--submit-on picks the node the job is submitted from, so it needs --submit inside a container")
)

// jobIDRe matches a single scheduler job ID.
// Slurm/LSF: pure digits. PBS: digits followed by .hostname (e.g. 12345.school.edu), with [] after the digits for an array. HTCondor: ClusterID.ProcessID (e.g. 12345.0).
var jobIDRe = regexp.MustCompile(`^\d+(\[\d*\])?(\.\S+)?$`)

var runCmd = &cobra.Command{
	Use:   "run [flags] <script> [script-args...]",
	Short: "Run a script with the overlays its #DEP: and #SLOT: lines name",
	Long: `Run a script with the overlays its #DEP: and #SLOT: lines name.

The first line picks the program:
  Bash : #!/bin/bash or #!/usr/bin/bash
  Other: #!/usr/bin/env <interpreter> or #!/bin/env <interpreter>
  With options: #!/usr/bin/env -S <interpreter> <options>

Headers are comment lines at the top of the script.

Overlay headers:
  #DEP: name/version      An overlay to load. It must be installed
  #DEP: /path/env.img     An overlay file (.sqf or .img)
  #SLOT: name default=o   An overlay that --slot name=OVERLAY can change

Container headers:
  #BIND: host:container   Bind mount, repeatable. $VAR is filled in
  #WRITABLE:              Mount .img overlays writable
  #FAKEROOT:              Run with fakeroot privileges

Job headers:
  #NRANK: 8               MPI ranks; CPUs, memory and GPUs are per rank
  #NNODE: 2               Nodes to spread the ranks over
  #NCPU: 4                CPUs
  #MEM: 16G               Memory; a bare number is GiB
  #TIME: 2h               Walltime; a bare number is hours
  #GPU: a100:2            GPUs: N, TYPE or TYPE:N
  #NAME: job              Job name
  #OUTPUT: and #ERROR:    Log files (stdout, stderr)
  #PARTITION: #ACCOUNT:   Partition and account

#DESC: text describes the script, and --dry-run shows it.

When it is submitted:
- A script with a job header or a scheduler directive is submitted as a job.
- In a job or a container, or with no scheduler, it runs right away.
- --submit always submits a job, and needs a scheduler.

Resources come from the first of these that sets one:
  1. The directives of this cluster's scheduler, such as #SBATCH.
  2. The job headers.
  3. The directives of another scheduler.

--dry-run exits 1 when the run would not start.`,
	Example: `  condatainer run script.sh            # Check dependencies, then run
  condatainer run script.sh arg1 arg2  # Pass arguments to the script
  condatainer run -o log/s1.out run_tool.sh sample1
  condatainer run -g a100:2 gpu_job.sh
  condatainer run -c 8 -m 16G -t 2h job.sh

  # Run one job after another
  JOB=$(condatainer run run_align.sh sample1)
  condatainer run --afterok "$JOB" run_quant.sh sample1`,
	Args:         cobra.MinimumNArgs(1),
	SilenceUsage: true, // Runtime errors should not show usage
	RunE:         runScript,
}

func init() {
	rootCmd.AddCommand(runCmd)
	runCmd.Flags().BoolVarP(&runWritableImg, "writable", "w", false, "Mount .img overlays as writable (default: read-only)")
	runCmd.Flags().StringVarP(&runStdout, "output", "o", "", "Override job stdout path (creates parent dir if needed)")
	runCmd.Flags().StringVarP(&runStderr, "error", "e", "", "Override job stderr path")
	runCmd.Flags().StringArrayVar(&runAfterOK, "afterok", nil, "Run after jobs succeed (colon-separated IDs, e.g. 123:456; repeatable)")
	runCmd.Flags().StringArrayVar(&runAfterNotOK, "afternotok", nil, "Run after jobs fail (colon-separated IDs; repeatable)")
	runCmd.Flags().StringArrayVar(&runAfterAny, "afterany", nil, "Run after jobs finish, any outcome (colon-separated IDs; repeatable)")
	runCmd.Flags().StringArrayVar(&runEnvSettings, "env", nil, "Set environment variable KEY=VALUE (repeatable)")
	runCmd.Flags().StringArrayVar(&runSlots, "slot", nil, "Overlay for a #SLOT:, as NAME=OVERLAY (repeatable)")
	runCmd.Flags().StringSliceVar(&runBindPaths, "bind", nil, "Bind mount HOST[:CONTAINER[:ro|rw]] (repeatable)")
	runCmd.Flags().BoolVarP(&runFakeroot, "fakeroot", "f", false, "Run with fakeroot privileges")
	runCmd.Flags().IntVarP(&runCPU, "cpu", "c", 0, "Override CPUs (per rank in an MPI job)")
	runCmd.Flags().StringVarP(&runMem, "mem", "m", "", "Override memory (per rank in an MPI job); a bare number is GiB")
	runCmd.Flags().StringVarP(&runTime, "time", "t", "", "Override walltime; a bare number is hours")
	runCmd.Flags().StringVarP(&runGPU, "gpu", "g", "", "Override GPUs (per rank in an MPI job), e.g. 1, a100:2, a100")
	runCmd.Flags().IntVar(&runRanks, "nrank", 0, "Override the MPI ranks of the job")
	runCmd.Flags().IntVar(&runNodes, "nnode", 0, "Override the nodes the ranks are spread over")
	runCmd.Flags().StringVarP(&runAccount, "account", "A", "", "Override billing/allocation account")
	runCmd.Flags().StringVarP(&runPartition, "partition", "p", "", "Override partition/queue")
	runCmd.Flags().StringSliceVar(&runExcludeNodes, "exclude-nodes", nil, "Override the excluded nodes (comma-separated; empty for none)")
	runCmd.Flags().BoolVar(&runDryRun, "dry-run", false, "Show what would happen, without doing it")
	runCmd.Flags().BoolVar(&runUsage, usage.Flag, false, "Print the wall time, CPU time and peak memory the run used")
	settings.AddSwitch(runCmd.Flags(), "scheduler.submit_job", "no-submit", "false", settings.Usage("Disable job submission (run locally)"))
	runCmd.Flags().BoolVar(&runSubmit, "submit", false, "Submit as a job, even from inside a job or a container")
	runCmd.Flags().StringVar(&runSubmitOn, "submit-on", "", "With --submit in a container, the node to submit from: localhost, login or a node name (default: host_run.on)")
	runCmd.Flags().StringVarP(&runName, "name", "n", "", "Override job name (letters, digits, '.', '_' and '-')")
	runCmd.Flags().StringVar(&runArray, "array", "", "Submit one job for each line of this file, its words as arguments")
	runCmd.Flags().IntVar(&runArrayLimit, "array-limit", 0, "With --array, the most jobs to run at once (0 = unlimited)")
	RegisterProjectFlags(runCmd, &runProjectDir)
	runCmd.Flags().SetInterspersed(false) // Stop flag parsing after script name; remaining args are passed to the script

	// Custom usage: two labeled sections — "Container Flags:" and "Job Flags:"
	runCmd.SetUsageFunc(func(cmd *cobra.Command) error {
		fmt.Fprintf(cmd.OutOrStderr(), "Usage:\n  %s\n", cmd.UseLine())
		if cmd.HasExample() {
			fmt.Fprintf(cmd.OutOrStderr(), "\nExamples:\n%s\n", cmd.Example)
		}
		container := pflag.NewFlagSet("", pflag.ContinueOnError)
		job := pflag.NewFlagSet("", pflag.ContinueOnError)
		cmd.LocalFlags().VisitAll(func(fl *pflag.Flag) {
			if runFlagUses[fl.Name] != runFlagContainer {
				job.AddFlag(fl)
			} else {
				container.AddFlag(fl)
			}
		})
		if container.HasFlags() {
			fmt.Fprintf(cmd.OutOrStderr(), "\nContainer Flags:\n%s", wrappedFlagUsages(container))
		}
		if job.HasFlags() {
			fmt.Fprintf(cmd.OutOrStderr(), "\nJob Flags:\n%s", wrappedFlagUsages(job))
		}
		if cmd.HasAvailableInheritedFlags() {
			fmt.Fprintf(cmd.OutOrStderr(), "\nGlobal Flags:\n%s", wrappedFlagUsages(cmd.InheritedFlags()))
		}
		return nil
	})
}

func runScript(cmd *cobra.Command, args []string) error {
	if err := checkRunFlags(cmd.Flags()); err != nil {
		ExitWithError("%v", err)
	}
	switch {
	case runSubmit && runInsideContainer():
		return submitThroughHost(cmd, args)
	case runSubmitOn != "":
		ExitWithError("%v", errSubmitOnNeedsSubmit)
	}
	if err := applyProjectFlag(runProjectDir); err != nil {
		return err
	}
	if err := checkDependencyIDs(); err != nil {
		ExitWithError("%v", err)
	}

	if runName != "" {
		if _, err := jobrequest.ParseName(runName); err != nil {
			ExitWithError("--name: %v", err)
		}
	}

	resFlags, err := parseResourceFlags(cmd.Flags())
	if err != nil {
		ExitWithError("%v", err)
	}

	if err := checkFlagEnv(runEnvSettings); err != nil {
		ExitWithError("%v", err)
	}
	if _, err := flagBinds(runBindPaths); err != nil {
		ExitWithError("%v", err)
	}

	// Build array spec early so we can validate before doing expensive work
	arraySpec, err := buildArraySpec()
	if err != nil {
		ExitWithError("%v", err)
	}

	scriptPath := args[0]
	scriptArgs := args[1:] // arguments for the script itself

	// Validate script exists
	if err := utils.CheckFile(scriptPath); err != nil {
		ExitWithError("Script file %s %v", scriptPath, err)
	}
	if err := requireTextScript(scriptPath); err != nil {
		ExitWithError("%v", err)
	}

	originScriptPath := scriptPath
	scriptPath, err = filepath.Abs(scriptPath)
	if err != nil {
		ExitWithError("Failed to get absolute path: %v", err)
	}

	// The run header is read once, here. Slots are bound first, since a conditional resource header chooses its line by the overlay a slot is bound to.
	// A .sub file has no headers, and its content script is not known until its specs are read.
	var header runscript.Header
	var slots *slotPlan
	var slotErr error
	slotsPlanned := !strings.HasSuffix(scriptPath, ".sub")
	subjects := jobrequest.Subjects{}
	if slotsPlanned {
		header = readRunScript(scriptPath, originScriptPath)
		slots, slotErr = planSlots(cmd.Context(), header, runSlots, scriptPath, projectCoversScript(scriptPath))
		subjects = slotSubjects(slots)
	}
	subjects.Skip = flagResourceHeaders()

	// 1. Read specs → resolve the content script (HTCondor: .sub → .sh; others: identity)
	contentScript, scriptSpecs := resolveScriptAndSpecs(scriptPath, header.Job, subjects)
	if !slotsPlanned {
		header = readRunScript(contentScript, contentScript)
	}
	if runSubmit {
		scriptSpecs = submitDefaultSpecs(scriptSpecs)
	}

	// CLI -o/-e/-n override script directives (highest priority)
	if scriptSpecs != nil {
		if runName != "" {
			scriptSpecs.Control.JobName = runName
		}
		if runStdout != "" {
			scriptSpecs.Control.Stdout = runStdout
		}
		if runStderr != "" {
			scriptSpecs.Control.Stderr = runStderr
		}
		// CLI -A/-p > script directive > scheduler default.
		if runAccount != "" {
			scriptSpecs.Control.Account = runAccount
		} else if scriptSpecs.Control.Account == "" {
			scriptSpecs.Control.Account = scheduler.Account()
		}
		if runPartition != "" {
			scriptSpecs.Control.Partition = runPartition
		} else if scriptSpecs.Control.Partition == "" {
			scriptSpecs.Control.Partition = scheduler.Partition()
		}
		// CLI --exclude-nodes > script directive > scheduler.exclude_nodes.
		if cmd.Flags().Changed("exclude-nodes") {
			if err := model.ValidateNodeNames(runExcludeNodes); err != nil {
				return err
			}
			scriptSpecs.Control.ExcludeNodes = append([]string{}, runExcludeNodes...)
		}
		if err := useSubmitDir(originScriptPath, scriptSpecs); err != nil {
			return err
		}
	}

	// CLI resource overrides (highest priority, only when spec is parsed). The ranks come first, since -m and -g are for each.
	if scriptSpecs != nil && scriptSpecs.Spec != nil && !jobKeepsResources() {
		if willSubmitRun(scriptSpecs) {
			if err := resFlags.applyLayout(scriptSpecs); err != nil {
				ExitWithError("%v", err)
			}
		}
		scriptSpecs.Spec.Override(resFlags.override())
	}

	// Conflict: --array flag + native scheduler array directive in the script
	if arraySpec != nil {
		if found := detectNativeArrayDirective(scriptSpecs); found != "" {
			ExitWithError("script contains native array directive %q; remove it and use --array flag instead", found)
		}
	}

	if err := checkSubmitFlag(); err != nil {
		ExitWithError("%v", err)
	}

	// A dependency the scheduler cannot express is refused here, before any
	// overlay is built or job submitted for this run.
	if deps := runDependencies(); len(deps) > 0 && willSubmitRun(scriptSpecs) {
		if err := scheduler.ActiveScheduler().Kind().CheckDependencies(deps); err != nil {
			ExitWithError("%v", err)
		}
	}

	// Taken before the script's own container headers are applied, which change the same variables: the job reads those itself.
	containerFlags := submittedFlagArgs(cmd.Flags())

	// 2. Container headers + dependency check/install
	applyScriptHeaders(header)
	// A project's lock governs what this script mounts. Resolved before the dry
	// run so a preview reports the identities the run would actually mount, not
	// whatever currently answers to their names.
	if runDryRun {
		projectAnnounced = true // The summary names the project.
	}
	warnOtherProject(contentScript, originScriptPath)
	projectRun, err := projectRunContext(cmd.Context(), contentScript, header, runDryRun)
	if err != nil {
		return err
	}

	needsJob := typedRunFlags(cmd.Flags(), runFlagNeedsJob)
	// Dry run: print summary and exit without executing
	if runDryRun {
		warnIgnoredRunFlags(cmd.Flags(), scriptSpecs)
		reasons := dryRunRefusals(cmd.Context(), contentScript, header, scriptSpecs, arraySpec, projectRun, needsJob)
		if err := checkRunDirs(contentScript, projectRun); err != nil {
			reasons = append(reasons, err.Error())
		}
		printDryRunSummary(cmd.Context(), header, contentScript, originScriptPath, scriptSpecs, scriptArgs, arraySpec, projectRun, len(reasons) == 0)
		if len(reasons) > 0 {
			return fmt.Errorf("the run would not start: %s", strings.Join(reasons, "; "))
		}
		return nil
	}

	if reasons := runRefusals(header, scriptSpecs, arraySpec, needsJob); len(reasons) > 0 {
		ExitWithError("the run cannot start: %s", strings.Join(reasons, "; "))
	}
	if err := checkRunDirs(contentScript, projectRun); err != nil {
		return err
	}
	warnIgnoredRunFlags(cmd.Flags(), scriptSpecs)
	// A run that starts here fills in its #BIND: lines. A submitted job fills them in on its node.
	if !willSubmitRun(scriptSpecs) {
		runBindPaths, _ = startBinds(header.Binds, runBindPaths)
	}
	var overlays []string
	// A project outside $HOME is otherwise unreachable from the container:
	// only the script's own directory is bound, and apptainer's automatic
	// binds cover $HOME and the working directory alone.
	var projectRoot string
	var resolved []scriptDep
	var mounts []project.Mount
	if projectRun != nil {
		overlays = projectRun.Overlays
		projectRoot = projectRun.Root
	} else if resolved, mounts, err = scriptDeps(cmd.Context(), header.DepValues(), filepath.Dir(contentScript)); err != nil {
		return err
	}
	if !slotsPlanned {
		slots, slotErr = planSlots(cmd.Context(), header, runSlots, contentScript, projectRun != nil)
	}
	missing, unusable := depProblems(resolved)
	refusals := overlayRefusals(missing, unusable, slotErr, true)
	if projectRun != nil {
		refusals = projectRefusals(projectRun, slotErr)
	}
	if len(refusals) > 0 {
		for _, refusal := range refusals {
			utils.PrintError("%s", refusal)
		}
		exit(ExitCodeError)
	}
	// A run in a project that submits a job leaves the list to the job, whose log keeps it.
	if projectRun == nil {
		printMounts(mounts, false)
		overlays = depFiles(resolved)
	} else if !willSubmitRun(scriptSpecs) {
		printMounts(projectRun.Mounts, true)
	}

	// The slots mount among the #DEP: lines, in the order the header writes them all. A submitted job repeats the slots by exact name.
	if projectRun == nil || !willSubmitRun(scriptSpecs) {
		printSlots(slots)
	}
	overlays = declaredOverlays(header, overlays, projectRun, slots)
	// Checked here too, so a job is not submitted only to fail on it.
	if refusals := mountRefusals(overlays); len(refusals) > 0 {
		for _, refusal := range refusals {
			utils.PrintError("%s", refusal)
		}
		exit(ExitCodeError)
	}
	if projectRun != nil {
		if err := holdPairedSnapshot(cmd.Context(), overlays, !willSubmitRun(scriptSpecs)); err != nil {
			return err
		}
	}
	containerFlags = append(containerFlags, slots.Flags()...)

	// After the dependencies, which may already supply a root, and after the
	// dry run, which must not build one. The script may be submitted to a node
	// that cannot build, so the default root is pinned here rather than
	// resolved there — unless the script's own overlays already name one.
	runBaseImage, err = ensureRootBaseImage(cmd.Context(), overlays)
	if err != nil {
		return err
	}

	// 3. In a job or a container the script runs in place, unless --submit asks for a new job
	if runsInPlace() {
		return runLocally(cmd.Context(), contentScript, projectRoot, overlays, scriptSpecs, scriptArgs)
	}

	// 4. Submit if scheduler specs present and scheduler available
	noScheduler := false
	if scheduler.Enabled() && model.HasSchedulerSpecs(scriptSpecs) {
		sched := scheduler.ActiveScheduler()
		if sched == nil {
			noScheduler = true
		} else {
			return submitRunJob(cmd.Context(), sched, originScriptPath, contentScript, scriptSpecs, runDependencies(), containerFlags, scriptArgs, arraySpec)
		}
	}
	if model.HasSchedulerSpecs(scriptSpecs) {
		scheduler.WarnUnusable()
	}
	if noScheduler {
		utils.PrintNote("No scheduler: running locally")
	}
	return runLocally(cmd.Context(), contentScript, projectRoot, overlays, scriptSpecs, scriptArgs)
}

// runDependencies returns the typed dependencies given by --afterok,
// --afternotok and --afterany.
func runDependencies() []model.Dependency {
	var deps []model.Dependency
	for _, flag := range []struct {
		values  []string
		depType string
	}{
		{runAfterOK, model.DependencyAfterOK},
		{runAfterNotOK, model.DependencyAfterNotOK},
		{runAfterAny, model.DependencyAfterAny},
	} {
		if ids := splitJobIDs(flag.values); len(ids) > 0 {
			deps = append(deps, model.Dependency{Type: flag.depType, JobIDs: ids})
		}
	}
	return deps
}

// splitJobIDs lists the job IDs of a dependency flag's values, each of which holds one or more joined by colons.
func splitJobIDs(values []string) []string {
	var ids []string
	for _, value := range values {
		for id := range strings.SplitSeq(value, ":") {
			ids = append(ids, strings.TrimSpace(id))
		}
	}
	return ids
}

// checkDependencyIDs refuses an --afterok, --afternotok or --afterany value that is empty or holds what is no job ID.
func checkDependencyIDs() error {
	for _, flag := range []struct {
		name   string
		values []string
	}{{"afterok", runAfterOK}, {"afternotok", runAfterNotOK}, {"afterany", runAfterAny}} {
		if slices.Contains(flag.values, "") {
			return fmt.Errorf("--%s is empty; the upstream job may have failed to submit or run locally", flag.name)
		}
		for _, id := range splitJobIDs(flag.values) {
			if !jobIDRe.MatchString(id) {
				return fmt.Errorf("--%s %q is not a valid job ID", flag.name, id)
			}
		}
	}
	return nil
}

// runInsideContainer is config.IsInsideContainer, replaceable by tests.
var runInsideContainer = config.IsInsideContainer

// runsInPlace reports whether this process runs the script itself instead of submitting it.
//   - A container does, since it has no scheduler.
//   - A job does, unless --submit asks for a new job.
func runsInPlace() bool {
	return runInsideContainer() || (jobenv.IsInsideJob() && !runSubmit)
}

// checkRunFlags refuses typed flags that conflict, or that lack the flag they belong to.
func checkRunFlags(fs *pflag.FlagSet) error {
	switch {
	case runSubmit && fs.Changed("no-submit"):
		return errSubmitWithNoSubmit
	case fs.Changed("array-limit") && runArray == "":
		return errArrayLimitNeedsArray
	case runArrayLimit < 0:
		return fmt.Errorf("%w, not %d", errArrayLimitNegative, runArrayLimit)
	}
	return nil
}

// checkSubmitFlag refuses --submit where it cannot submit, so it never runs the script locally instead.
//   - A config that turns submission off is the same refusal as no scheduler.
func checkSubmitFlag() error {
	if !runSubmit {
		return nil
	}
	err := scheduler.CanSubmit()
	if err == nil && scheduler.ActiveScheduler() == nil {
		err = model.ErrSchedulerNotFound
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errSubmitNoScheduler, err)
	}
	return nil
}

// submitDefaultSpecs gives a script that declares no resources the default job settings (scheduler.ncpu, scheduler.mem and scheduler.time), so --submit submits it as it would any job.
//   - A script that declares resources is returned as it is.
func submitDefaultSpecs(specs *model.ScriptSpecs) *model.ScriptSpecs {
	if model.HasSchedulerSpecs(specs) {
		return specs
	}
	if specs == nil {
		specs = &model.ScriptSpecs{}
	}
	rs := model.GetSpecDefaults()
	rs.Nodes, rs.MemPerRankMB, rs.MemPerNodeMB = 1, rs.MemPerNodeMB, 0
	specs.Spec = &rs
	specs.HasDirectives = true
	return specs
}

// submitThroughHost runs this `condatainer run --submit` on the host, through host-run, and exits with its exit code.
//   - The host runs the same command with the same flags, except --submit-on, which picks the node.
//   - Output and the job ID come back on the streams they were written to.
func submitThroughHost(cmd *cobra.Command, args []string) error {
	argv := append([]string{"condatainer", "run"}, flagArgv(cmd.Flags(), map[string]bool{"submit-on": true})...)
	return runOnHost(cmd.Context(), append(argv, args...), runSubmitOn, "--submit")
}

// flagArgv is the flags that were set on the command line, as arguments, except the ones in skip.
//   - A bool or a value is --name=value, and a list is one --name=value for each element. An empty list is --name=.
func flagArgv(fs *pflag.FlagSet, skip map[string]bool) []string {
	var argv []string
	fs.Visit(func(fl *pflag.Flag) {
		if skip[fl.Name] {
			return
		}
		values := []string{fl.Value.String()}
		if list, ok := fl.Value.(pflag.SliceValue); ok {
			if values = list.GetSlice(); len(values) == 0 {
				values = []string{""}
			}
		}
		for _, v := range values {
			argv = append(argv, "--"+fl.Name+"="+v)
		}
	})
	return argv
}

// willSubmitRun reports whether this run goes to a scheduler rather than running
// locally, which is when a dependency has anything to apply to.
func willSubmitRun(specs *model.ScriptSpecs) bool {
	return scheduler.Enabled() && model.HasSchedulerSpecs(specs) &&
		!runsInPlace() && scheduler.ActiveScheduler() != nil
}

// resourceFlags are the typed values of --nrank, --nnode, -c, -m, -t and -g. A flag that was not typed is zero.
type resourceFlags struct {
	ranks int
	nodes int
	cpus  int
	memMB int64
	time  time.Duration
	gpu   *model.GpuSpec
}

// parseResourceFlags reads and checks the resource flags that were typed, whether or not they have an effect.
func parseResourceFlags(fs *pflag.FlagSet) (resourceFlags, error) {
	var f resourceFlags
	if fs.Changed("cpu") {
		if runCPU < 1 {
			return f, fmt.Errorf("--cpu %d: must be at least 1", runCPU)
		}
		f.cpus = runCPU
	}
	if fs.Changed("nrank") {
		if runRanks < 1 {
			return f, fmt.Errorf("--nrank %d: must be at least 1", runRanks)
		}
		f.ranks = runRanks
	}
	if fs.Changed("nnode") {
		if runNodes < 1 {
			return f, fmt.Errorf("--nnode %d: must be at least 1", runNodes)
		}
		f.nodes = runNodes
	}
	if runMem != "" {
		mb, err := units.ParseSizeInput(runMem)
		if err != nil {
			return f, fmt.Errorf("--mem %q: %v", runMem, err)
		}
		f.memMB = mb
	}
	if runTime != "" {
		d, err := units.ParseTimeInput(runTime)
		if err != nil {
			return f, fmt.Errorf("--time %q: %v", runTime, err)
		}
		f.time = d
	}
	if runGPU != "" {
		gpu, err := model.ParseGPU(runGPU)
		if err != nil {
			return f, fmt.Errorf("--gpu %q: %v", runGPU, err)
		}
		gpu.Per = model.GpuPerRank
		f.gpu = gpu
	}
	return f, nil
}

// applyLayout lays --nrank and --nnode over the script's ranks and nodes.
//   - The #NNODE: of a script is checked here, since --nrank can give it the ranks it needs.
func (f resourceFlags) applyLayout(specs *model.ScriptSpecs) error {
	if err := specs.Spec.SetLayout(f.ranks, f.nodes); err != nil || specs.NativeResources {
		return err
	}
	return specs.Spec.CheckNodes()
}

// override is -c, -m, -t and -g as a resource spec to lay over the script's. The CPUs, the memory and the GPUs are for one rank.
func (f resourceFlags) override() *model.ResourceSpec {
	return &model.ResourceSpec{CpusPerRank: f.cpus, MemPerRankMB: f.memMB, Time: f.time, Gpu: f.gpu}
}

// jobKeepsResources reports whether this run is in a job, which keeps the resources it was given.
//   - -c, -m, -t and -g have no effect there. --submit starts a new job, which they apply to.
func jobKeepsResources() bool {
	return jobenv.IsInsideJob() && !runSubmit
}

// useSubmitDir makes a job run where it was submitted from, and refuses a script that names another directory.
//   - A local run and a submitted job then start in the same place.
//   - The job script always names the directory, because PBS otherwise starts a job in $HOME.
func useSubmitDir(script string, specs *model.ScriptSpecs) error {
	if specs.Control.WorkDir != "" {
		return fmt.Errorf("%s sets a working directory; remove it and run from that directory", script)
	}
	if cwd, err := os.Getwd(); err == nil {
		specs.Control.WorkDir = cwd
	}
	return nil
}

// flagResourceHeaders lists the resource headers that a flag already sets.
func flagResourceHeaders() []string {
	var keys []string
	for header, set := range map[string]bool{"#NRANK": runRanks > 0, "#NNODE": runNodes > 0, "#NCPU": runCPU > 0, "#MEM": runMem != "", "#TIME": runTime != "", "#GPU": runGPU != ""} {
		if set {
			keys = append(keys, header)
		}
	}
	return keys
}

// resolveScriptAndSpecs tries to read scheduler specs, with the script's job headers as run read them, and resolves the content script path.
//   - For HTCondor .sub files: specs.ScriptPath is the bash executable — returned as contentScript.
//   - For SLURM/PBS/LSF: contentScript == scriptPath.
//   - A job header the directives conflict with, or a conditional header no line answers, exits.
//   - On another failure: prints a warning and returns (scriptPath, nil).
func resolveScriptAndSpecs(scriptPath string, job jobrequest.Request, subjects jobrequest.Subjects) (string, *model.ScriptSpecs) {
	specs, err := scheduler.ReadScriptSpecsFor(scriptPath, job, subjects)
	if errors.Is(err, model.ErrInvalidHeader) {
		ExitWithError("%v", err)
	}
	if err != nil {
		utils.PrintWarning("Failed to parse scheduler specs: %v", err)
		return scriptPath, nil
	}
	contentScript := scriptPath
	if specs != nil && specs.ScriptPath != "" && specs.ScriptPath != scriptPath {
		contentScript = specs.ScriptPath
	}
	if !filepath.IsAbs(contentScript) {
		if abs, err := filepath.Abs(contentScript); err == nil {
			contentScript = abs
		}
	}
	return contentScript, specs
}

// readRunScript refuses a script that is not a run script, and reads its run header.
//   - A header the run does not read is refused here, before anything is resolved or submitted.
//   - shown is the path of the same script to print.
func readRunScript(script, shown string) runscript.Header {
	if err := requireInterpreterLine(shown); err != nil {
		ExitWithError("%v", err)
	}
	if err := requireNotBuildRecipe(shown); err != nil {
		ExitWithError("%v", err)
	}
	text, err := os.ReadFile(script)
	if err != nil {
		ExitWithError("failed to read script: %v", err)
	}
	header, err := runscript.Parse(shown, text)
	if err != nil {
		ExitWithError("%v", err)
	}
	return header
}

// applyScriptHeaders adds the script's #WRITABLE: and #FAKEROOT: to the run options.
func applyScriptHeaders(header runscript.Header) {
	runWritableImg = runWritableImg || header.Writable
	runFakeroot = runFakeroot || header.Fakeroot
}

// startBinds is the binds of a run that starts here: the #BIND: lines filled in from the environment, then the --bind values.
//   - A line whose container path a --bind names is replaced, and nothing else of it is filled in.
//   - A line that cannot be filled in stays as written and is a problem.
func startBinds(lines, flags []string) (binds, problems []string) {
	typed, err := flagBinds(flags)
	if err != nil {
		return nil, []string{err.Error()}
	}
	replaced := map[string]bool{}
	for _, f := range typed {
		if b, err := mount.ParseBind(f); err == nil {
			replaced[container.ContainerPath(b.Host, b.Dest)] = true
		}
	}
	for _, line := range lines {
		bind, err := mount.ParseVarBind(line)
		if err == nil {
			if target, err := bind.FillTarget(os.LookupEnv); err == nil && replaced[container.ContainerPath(target.Host, target.Dest)] {
				continue
			}
			bind, err = bind.Fill(os.LookupEnv)
		}
		if err != nil {
			problems = append(problems, fmt.Sprintf("#BIND: %s: %v", line, err))
			binds = append(binds, line)
			continue
		}
		binds = append(binds, bind.String())
	}
	return append(binds, typed...), problems
}

// listedBinds is the binds a dry run lists: for a run that starts here as startBinds gives them, else each #BIND: line and --bind as written.
func listedBinds(header runscript.Header, specs *model.ScriptSpecs) []string {
	if willSubmitRun(specs) {
		return slices.Concat(header.Binds, runBindPaths)
	}
	binds, _ := startBinds(header.Binds, runBindPaths)
	return binds
}

// runRefusals lists what stops a run once the script's headers are read, in the order the run checks it.
//   - needsJob is the typed flags that are refused when no job is submitted.
//   - The real run and the dry run both read it.
//   - An HTCondor job is one slot on one machine, so a submit of more than one rank is refused there.
func runRefusals(header runscript.Header, specs *model.ScriptSpecs, arraySpec *model.ArraySpec, needsJob []string) []string {
	var reasons []string
	// A submitted job fills in its #BIND: lines, since a variable may exist only on its node.
	if !willSubmitRun(specs) {
		_, reasons = startBinds(header.Binds, runBindPaths)
	}
	if model.IsUnparsed(specs) {
		reasons = append(reasons, fmt.Sprintf("the scheduler directives cannot be read: %v", specs.SpecErr))
	}
	if arraySpec != nil && len(arraySpec.BlankLines) > 0 {
		reasons = append(reasons, fmt.Sprintf("the --array file has blank lines (line %s)", joinInts(arraySpec.BlankLines)))
	}
	if len(needsJob) > 0 && !model.IsUnparsed(specs) && !willSubmitRun(specs) {
		verb := "needs"
		if len(needsJob) > 1 {
			verb = "need"
		}
		reasons = append(reasons, fmt.Sprintf("%s %s a new job, but this run stays in place", strings.Join(needsJob, ", "), verb))
	}
	if reason := writableRefusal(specs, arraySpec); reason != "" {
		reasons = append(reasons, reason)
	}
	if willSubmitRun(specs) {
		reasons = append(reasons, logRefusals(specs)...)
	}
	if ranks := getRanks(specs); ranks > 1 && willSubmitRun(specs) {
		if k := scheduler.ActiveScheduler().Kind(); !k.MultiRank {
			reasons = append(reasons, fmt.Sprintf("%s runs no job with more than one rank (%d ranks)", k.Type, ranks))
		} else if _, ok := detectMpi(); !ok {
			reasons = append(reasons, fmt.Sprintf("%d ranks need mpiexec, which is not on PATH", ranks))
		}
	}
	return reasons
}

// logRefusals says which of a job's log paths is a folder.
//   - A scheduler that writes a file of its own into it is not refused.
func logRefusals(specs *model.ScriptSpecs) []string {
	if scheduler.ActiveScheduler().Kind().LogsIntoFolder {
		return nil
	}
	var reasons []string
	for _, log := range []struct{ name, written, path string }{
		{"stdout", specs.Control.Stdout, specs.Control.AbsStdout()},
		{"stderr", specs.Control.Stderr, specs.Control.AbsStderr()},
	} {
		if log.written != "" && (strings.HasSuffix(log.written, "/") || utils.DirExists(log.path)) {
			reasons = append(reasons, fmt.Sprintf("the job's %s %s is a folder, not a file", log.name, log.written))
		}
	}
	return reasons
}

// joinInts writes numbers as a comma-separated list.
func joinInts(numbers []int) string {
	out := make([]string, len(numbers))
	for i, n := range numbers {
		out[i] = strconv.Itoa(n)
	}
	return strings.Join(out, ", ")
}

// writableRefusal says why --writable cannot be used, or "" when it can.
//   - Array subjobs and ranks run at the same time, and a writable overlay is locked to one of them.
//   - A run in a job with more than one rank is one of those ranks.
func writableRefusal(specs *model.ScriptSpecs, arraySpec *model.ArraySpec) string {
	if !runWritableImg {
		return ""
	}
	switch ranks := getRanks(specs); {
	case arraySpec != nil:
		return "--writable cannot be used with --array: subjobs run at the same time"
	case ranks > 1:
		return fmt.Sprintf("--writable cannot be used with more than one rank (%d ranks)", ranks)
	case runsInPlace() && scheduler.InMultiRankJob():
		return "--writable cannot be used in a job with more than one rank"
	}
	return ""
}

// joinSlotOverlays adds the overlays of slots to those of the #DEP: lines, and returns the slot problem that is left, if any.
//   - A problem of the lock itself is in both, and is listed once.
func joinSlotOverlays(unresolved []project.Unresolved, slotErr error) ([]project.Unresolved, error) {
	var slots *errSlotUnresolved
	if !errors.As(slotErr, &slots) {
		return unresolved, slotErr
	}
	all := slices.Clone(unresolved)
	for _, u := range slots.Unresolved {
		if u.Slot != "" || !slices.Contains(all, u) {
			all = append(all, u)
		}
	}
	return all, nil
}

// projectRefusals is what stops a run in a project at its overlays: those of the #DEP: lines and the slots together, then another slot problem.
func projectRefusals(projectRun *projectContext, slotErr error) []string {
	unresolved, slotErr := joinSlotOverlays(projectRun.Unresolved, slotErr)
	var refusals []string
	if err := project.RefusalOf(projectRun.Root, unresolved); err != nil {
		refusals = append(refusals, err.Error())
	}
	if slotErr != nil {
		refusals = append(refusals, slotErr.Error())
	}
	return refusals
}

// unresolvedOverlays tells the overlays a project run finds nothing for from the files that differ from their pins, and from what else is wrong.
func unresolvedOverlays(unresolved []project.Unresolved) (missing, others []string) {
	var files []string
	for _, u := range unresolved {
		switch {
		case u.Changed != "":
			files = append(files, u.Changed)
		case u.Missing:
			missing = append(missing, u.Shown())
		default:
			others = append(others, u.Shown()+": "+u.Reason)
		}
	}
	if len(files) > 0 {
		others = append([]string{"changed files: " + strings.Join(files, ", ")}, others...)
	}
	return missing, others
}

// dryRunRefusals lists what would stop the real run before it starts, in the
// order the run checks it: runRefusals, then the overlays.
// A project run has already resolved its dependencies.
func dryRunRefusals(ctx context.Context, script string, header runscript.Header, specs *model.ScriptSpecs, arraySpec *model.ArraySpec, projectRun *projectContext, needsJob []string) []string {
	reasons := runRefusals(header, specs, arraySpec, needsJob)
	slots, slotErr := planSlots(ctx, header, runSlots, script, projectRun != nil)
	if projectRun != nil {
		unresolved := projectRun.Unresolved
		snapshot, err := pairedSnapshot(ctx, declaredOverlays(header, nil, projectRun, slots))
		switch {
		case err != nil:
			reasons = append(reasons, err.Error())
		case snapshot != nil:
			// A #DEP: that names the env.sqf itself has it in the list already.
			for _, u := range snapshot.Unresolved {
				if !slices.ContainsFunc(unresolved, func(other project.Unresolved) bool { return other.Request == u.Request }) {
					unresolved = append(slices.Clip(unresolved), u)
				}
			}
		}
		unresolved, slotErr = joinSlotOverlays(unresolved, slotErr)
		missing, others := unresolvedOverlays(unresolved)
		refusals := overlayRefusals(missing, others, slotErr, false)
		if len(refusals) == 0 {
			refusals = mountRefusals(declaredOverlays(header, nil, projectRun, slots))
		}
		return append(reasons, refusals...)
	}
	resolved, _, err := scriptDeps(ctx, header.DepValues(), filepath.Dir(script))
	if err != nil {
		return append(reasons, err.Error())
	}
	missing, unusable := depProblems(resolved)
	refusals := overlayRefusals(missing, unusable, slotErr, false)
	if len(refusals) == 0 {
		refusals = mountRefusals(declaredOverlays(header, depFiles(resolved), nil, slots))
	}
	return append(reasons, refusals...)
}

// mountRefusals lists why a container could not mount overlays, which are all there.
//   - Each is checked by itself, then all together.
//   - A .sif here is always the root the script runs in, so it needs /bin/bash.
func mountRefusals(overlays []string) []string {
	var refusals []string
	for _, overlay := range overlays {
		err := requireFormat(overlay)
		switch {
		case err != nil:
		case utils.IsImg(overlay):
			if err = image.CheckAvailable(overlay, runWritableImg); err == nil {
				_, _, err = container.AutoEnableFakeroot(overlay, runWritableImg, runFakeroot)
			}
		case utils.IsSif(overlay):
			err = sif.RequireBash(overlay)
		}
		if err != nil {
			refusals = append(refusals, err.Error())
		}
	}
	if len(refusals) > 0 {
		return refusals
	}
	if err := container.CheckOverlays(overlays); err != nil {
		return []string{err.Error()}
	}
	return nil
}

// declaredOverlays lists the overlays of the #DEP: and #SLOT: lines in the order the header writes them, so the last of a type is topmost.
//   - deps are the resolved #DEP: files, one per line outside a project. In a project the project run holds them with their lines.
func declaredOverlays(header runscript.Header, deps []string, projectRun *projectContext, slots *slotPlan) []string {
	var placed []mount.Placed
	if projectRun != nil {
		placed = slices.Clone(projectRun.Placed)
	} else {
		for i, d := range header.Deps {
			if i < len(deps) {
				placed = append(placed, mount.Placed{Line: d.Line, Path: deps[i]})
			}
		}
	}
	if slots != nil {
		for _, m := range slots.Mounts {
			placed = append(placed, mount.Placed{Line: m.Binding.Line, Path: m.Path})
		}
	}
	return mount.InHeaderOrder(placed)
}

// depProblems tells the #DEP: overlays that are missing from the files that are there but cannot be used, each with its reason.
func depProblems(resolved []scriptDep) (missing, unusable []string) {
	for _, d := range resolved {
		switch {
		case d.Unusable():
			unusable = append(unusable, fmt.Sprintf("%s %v", d.Request, d.Problem))
		case d.Missing():
			missing = append(missing, d.Request)
		}
	}
	return missing, unusable
}

// overlayRefusals is what stops a run at its overlays: every missing one in one list, then each other problem.
//   - missing are the #DEP: overlays. The slot overlays in slotErr come after them.
//   - lines puts each overlay of the list on its own line.
func overlayRefusals(missing, others []string, slotErr error, lines bool) []string {
	var slots *errSlotUnresolved
	if errors.As(slotErr, &slots) {
		for _, u := range slots.Unresolved {
			missing = append(slices.Clip(missing), u.Shown())
		}
	} else if slotErr != nil {
		others = slices.Concat(others, []string{slotErr.Error()})
	}
	if len(missing) == 0 {
		return others
	}
	list := "missing overlays: " + strings.Join(missing, ", ")
	if lines {
		list = "missing overlays:\n  - " + strings.Join(missing, "\n  - ")
	}
	return slices.Concat([]string{list}, others)
}

// depFiles are the files a run mounts for its #DEP: lines, one for each line.
func depFiles(resolved []scriptDep) []string {
	overlays := make([]string, len(resolved))
	for i, d := range resolved {
		overlays[i] = d.Path
	}
	return overlays
}

// effectiveResourceSpec resolves the resources of a run: the config defaults, then the script's spec with the flags on it, then the allocation of the job it runs in.
//   - The spec of a script with no resources holds the defaults, so the flags apply to it.
//   - A run in place gets the allocation it runs in.
//   - A job with more than one rank is not read. The script's own spec stands.
//   - A submitted job is a new job, so the job that submits it does not apply.
func effectiveResourceSpec(specs *model.ScriptSpecs) *model.ResourceSpec {
	rs := model.GetSpecDefaults()
	if specs != nil && specs.Spec != nil {
		rs = *specs.Spec
	}
	if runsInPlace() && !scheduler.InMultiRankJob() {
		rs.Override(scheduler.CurrentJobResources())
	}
	return &rs
}

// memoryGuessWarning is the warning for a run in a one-rank job whose memory the job does not report, or "".
//   - MEM is then the script's #MEM or the scheduler.mem setting, which may not be what the job has.
func memoryGuessWarning(specs *model.ScriptSpecs) string {
	if specs == nil || specs.Spec == nil || !jobenv.IsInsideJob() || !runsInPlace() || scheduler.InMultiRankJob() {
		return ""
	}
	if job := scheduler.CurrentJobResources(); job != nil && job.GetMemPerRankMB() > 0 {
		return ""
	}
	return "Job memory is unknown. MEM is set from the script and config."
}

// resourceEnvSettings is the resource variables a script run here gets.
//   - A job with more than one rank gets OMP_NUM_THREADS when it is unset, and nothing else.
//   - When the script's directives could not be parsed (Spec == nil) the live job's resources are used.
//   - In a job they are the job's size, set every time, so NCPU always equals CNT_JOB_NCPU. Outside a job the script and the flags decide.
//   - -c replaces an OMP_NUM_THREADS that is already set, except in a job, where -c has no effect.
func resourceEnvSettings(specs *model.ScriptSpecs) []string {
	if scheduler.InMultiRankJob() {
		return scheduler.MultiRankEnvVars()
	}
	if specs == nil || specs.Spec == nil {
		return liveJobResourceEnvSettings()
	}
	return scheduler.RunEnvVars(effectiveResourceSpec(specs), runCPU > 0 && !jobenv.IsInsideJob())
}

// liveJobResourceEnvSettings returns the resource variables of the job this process runs in, for a run whose script directives did not parse.
// Returns nil when not in a job or when the scheduler gives no resource value.
func liveJobResourceEnvSettings() []string {
	jobRes := scheduler.CurrentJobResources()
	if jobRes == nil || (jobRes.CpusPerRank == 0 && jobRes.GetMemPerRankMB() == 0) {
		return nil
	}
	return scheduler.RunEnvVars(jobRes, false)
}

// runTmpDirSetting is CNT_RUN_TMPDIR, the directory for temporary files on the machine the script runs on.
//   - It is set in every run, in a job or not, so a script reads one name on every scheduler.
func runTmpDirSetting() string {
	return "CNT_RUN_TMPDIR=" + config.GetRunTmpDir()
}

// localBinds orders the binds of a run that starts here, where a later one wins at a container path.
//   - The script's directory and the project root come first, then the configured binds, then those of #BIND: and --bind.
//   - An empty projectRoot is a run outside a project.
func localBinds(scriptDir, projectRoot string, configured, own []string) []string {
	return slices.Concat(container.NamedDirBinds(scriptDir), container.NamedDirBinds(projectRoot), configured, own)
}

// checkRunDirs refuses a script, a project or a current directory whose path cannot be mounted.
//   - It is checked before a job is submitted, since the job starts in the same directory.
func checkRunDirs(script string, projectRun *projectContext) error {
	dirs := []string{filepath.Dir(script)}
	if projectRun != nil {
		dirs = append(dirs, projectRun.Root)
	}
	binds, _ := resolveConfigBinds()
	return container.CheckDirs(binds, dirs...)
}

// runLocally executes the script in the container with the given overlays.
func runLocally(ctx context.Context, contentScript, projectRoot string, overlays []string, specs *model.ScriptSpecs, scriptArgs []string) error {
	usage.Configure(usage.KindRun, runUsage)
	usage.Worked()
	command, err := scriptCommand(contentScript, scriptArgs)
	if err != nil {
		ExitWithError("%v", err)
	}

	// Auto-bind the script's directory so it's accessible inside the container.
	// (Scheduler will copy the script to a temp location)
	bindPaths := localBinds(filepath.Dir(contentScript), projectRoot, configBinds(), runBindPaths)

	rs := effectiveResourceSpec(specs)
	gpuRequested := rs.Gpu != nil && rs.Gpu.Count > 0
	if warning := memoryGuessWarning(specs); warning != "" {
		utils.PrintWarning("%s", warning)
	}

	options := execpkg.Options{
		Overlays:     overlays,
		Command:      command,
		WritableImg:  runWritableImg,
		EnvSettings:  slices.Concat(resourceEnvSettings(specs), []string{runTmpDirSetting()}, runEnvSettings),
		BindPaths:    bindPaths,
		Fakeroot:     runFakeroot,
		BaseImage:    runBaseImage,
		HidePrompt:   true,
		GpuRequested: gpuRequested,
		HostRun:      hostrun.KindRun,
	}

	plan, err := execpkg.Prepare(ctx, options)
	if err != nil {
		return err
	}
	return launchContainer(ctx, plan)
}

// scriptCommand returns the command that runs a script inside the container.
//   - The interpreter and its argument come from the script's first line, as the kernel reads them. The executable bit is not read.
func scriptCommand(script string, args []string) ([]string, error) {
	text, err := os.ReadFile(script)
	if err != nil {
		return nil, fmt.Errorf("failed to read script: %w", err)
	}
	interpreter, argument, err := notation.ShebangCommand(text)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", script, err)
	}
	command := []string{interpreter}
	if argument != "" {
		command = append(command, argument)
	}
	return append(append(command, script), args...), nil
}

// dryLine is one overlay of a dry run: whether a run would mount it, what is written for it, and why not when it would not.
type dryLine struct {
	ok    bool
	text  string
	cause string
}

func (l dryLine) String() string {
	mark := utils.StyleSuccess("✓")
	if !l.ok {
		mark = utils.StyleError("✗")
	}
	if l.cause != "" {
		return fmt.Sprintf("%s %s  %s", mark, l.text, utils.StyleWarning("("+l.cause+")"))
	}
	return mark + " " + l.text
}

// dryBase is the root a run would use, read without building anything.
//   - It is written by its name, and in a project by the pin's name@identity. A root that records no name is written by its path.
func dryBase(ctx context.Context, projectRun *projectContext) dryLine {
	if runBaseImage != "" {
		if err := utils.CheckFile(runBaseImage); err != nil {
			return dryLine{text: runBaseImage, cause: err.Error()}
		}
		return dryLine{ok: true, text: runBaseImage}
	}
	var overlays []string
	if projectRun != nil {
		overlays = projectRun.Overlays
	}
	path, err := previewRootBaseImage(ctx, overlays)
	switch {
	case err != nil:
		return dryLine{text: "base", cause: err.Error()}
	case path == "":
		return dryLine{ok: true, text: "(supplied by one of the mounted overlays)"}
	}
	if err := utils.CheckFile(path); err != nil {
		return dryLine{text: path, cause: err.Error()}
	}
	if projectRun != nil {
		if m, ok := projectBaseMount(ctx); ok {
			return dryLine{ok: true, text: mountTarget(m)}
		}
	}
	if rt, err := meta.ReadRuntime(path); err == nil && rt.Name != "" {
		return dryLine{ok: true, text: rt.Name}
	}
	return dryLine{ok: true, text: path}
}

// writeDryDependencies prints the root and one line for each #DEP:, under a count.
func writeDryDependencies(count string, base dryLine, lines []dryLine) {
	fmt.Printf("%s (%s)\n", utils.StyleTitle("Dependencies:"), count)
	fmt.Printf("  Base:       %s\n", base)
	for _, line := range lines {
		fmt.Printf("    %s\n", line)
	}
}

// dryDependencies prints the dependencies of a dry run outside a project, in the order the script writes them.
func dryDependencies(base dryLine, resolved []scriptDep) {
	lines := make([]dryLine, len(resolved))
	found, missing := 0, 0
	for i, d := range resolved {
		line := dryLine{ok: !d.Missing(), text: d.Request}
		switch {
		case d.State == depMissingFile:
			line.cause = d.Problem.Error()
		case d.Missing():
			line.cause = "not installed"
		case !d.IsFile() && d.Name != "" && d.Name != d.Request:
			line.text += " → " + d.Name
		}
		lines[i] = line
	}
	for _, line := range lines {
		if line.ok {
			found++
		} else {
			missing++
		}
	}
	writeDryDependencies(fmt.Sprintf("%d found, %d missing", found, missing), base, lines)
}

// printDryRunSummary prints what `condatainer run` would do without executing. starts is false when the run would be refused, and then no action is named.
func printDryRunSummary(ctx context.Context, header runscript.Header, contentScript, originScript string, specs *model.ScriptSpecs, scriptArgs []string, arraySpec *model.ArraySpec, projectRun *projectContext, starts bool) {
	fmt.Printf("Dry run: %s\n", specs.ScriptPath)

	if header.Desc != "" {
		fmt.Printf("  %s\n", header.Desc)
	}
	// A dry run reports the base rather than building it, so an uninstalled one shows as the error the real run would hit.
	base := dryBase(ctx, projectRun)
	if projectRun == nil && len(header.Deps) > 0 {
		if standing, err := standingProjectHere(); err == nil && standing != nil {
			fmt.Printf("Project: %s (script not locked)\n", standing.Root)
		}
	}
	if projectRun != nil {
		projectDryDependencies(base, projectRun)
	} else if resolved, _, err := scriptDeps(ctx, header.DepValues(), filepath.Dir(contentScript)); err != nil {
		fmt.Printf("%s Could not read dependencies: %v\n", utils.StyleError("[ERR]"), err)
	} else {
		dryDependencies(base, resolved)
	}

	printDryRunSlots(ctx, header, contentScript, projectRun != nil)

	// Scheduler specs
	if specs != nil && specs.Spec == nil && specs.HasDirectives {
		hostType := scheduler.HostType()
		if hostType != model.SchedulerUnknown && specs.ScriptType != hostType {
			fmt.Printf("Resource specs: %s\n",
				utils.StyleError(fmt.Sprintf("(not read: %s directives cannot be translated to %s)", specs.ScriptType, hostType)))
		} else {
			fmt.Printf("Resource specs: %s\n", utils.StyleWarning("(not read: the script's directives have an error)"))
		}
	} else if specs != nil && specs.Spec != nil {
		rs := effectiveResourceSpec(specs)
		fmt.Printf("%s\n", utils.StyleTitle("Resource specs:"))
		ntasks := getRanks(specs)
		isMPI := ntasks > 1

		if isMPI {
			// MPI or Hybrid: show rank geometry first
			fmt.Printf("  MPI Ranks:  %d\n", ntasks)
			if rs.Nodes > 0 {
				fmt.Printf("  Nodes:      %d\n", rs.Nodes)
			}
			if rs.CpusPerRank > 1 {
				// Hybrid: also show per-rank thread count
				fmt.Printf("  CPU/Rank:   %d\n", rs.CpusPerRank)
			}
		} else {
			// Pure OpenMP / single-rank
			if rs.CpusPerRank > 0 {
				fmt.Printf("  CPU:        %d\n", rs.CpusPerRank)
			}
		}

		if memPerRankMB := rs.GetMemPerRankMB(); memPerRankMB > 0 {
			memLabel := "Mem/Rank:  "
			if !isMPI {
				memLabel = "Mem:       "
			} else if scheduler.RanksShareMem(rs) {
				memLabel = "Mem/Node:  "
			}
			fmt.Printf("  %s %s\n", memLabel, units.FormatSizeInput(memPerRankMB))
			if warning := memoryGuessWarning(specs); warning != "" {
				utils.PrintWarning("%s", warning)
			}
		}
		// Only a submitted job has a time. A run neither enforces nor exports one.
		if rs.Time > 0 && willSubmitRun(specs) {
			fmt.Printf("  Time:       %s\n", units.FormatTimeDetail(rs.Time))
		}
		if rs.Gpu != nil {
			share := ""
			if isMPI {
				share = map[model.GpuShare]string{model.GpuPerNode: " per node", model.GpuPerRank: " per rank", model.GpuPerJob: " in all"}[rs.Gpu.Per]
			}
			if rs.Gpu.Type != "" {
				fmt.Printf("  GPU:        %s x%d%s\n", rs.Gpu.Type, rs.Gpu.Count, share)
			} else {
				fmt.Printf("  GPU:        %d%s\n", rs.Gpu.Count, share)
			}
		}
		if rs.Exclusive {
			fmt.Printf("  Exclusive:  yes\n")
		}
		if isMPI {
			mpiexecPath, ok := detectMpi()
			if !ok {
				fmt.Printf("  mpiexec:    %s\n", utils.StyleError("not found"))
			} else {
				fmt.Printf("  mpiexec:    %s\n", mpiexecPath)
			}
		}

		printDryRunConditions(specs.Conditions)

		if willSubmitRun(specs) {
			printDryRunJob(originScript, specs, arraySpec)
		}
	}

	// Container args
	binds := listedBinds(header, specs)
	hasContainerArgs := len(runEnvSettings) > 0 || len(binds) > 0 || runFakeroot || runWritableImg
	if hasContainerArgs {
		fmt.Printf("%s\n", utils.StyleTitle("Container args:"))
		for _, env := range runEnvSettings {
			fmt.Printf("  Env:        %s\n", env)
		}
		for _, bind := range binds {
			fmt.Printf("  Bind:       %s\n", bind)
		}
		if runFakeroot {
			fmt.Printf("  Fakeroot:   yes\n")
		}
		if runWritableImg {
			fmt.Printf("  Writable:   yes\n")
		}
	}

	// Script args (array args prepended, then fixed CLI args)
	hasScriptArgs := arraySpec != nil || len(scriptArgs) > 0
	if hasScriptArgs {
		fmt.Printf("%s\n", utils.StyleTitle("Script args:"))
		if arraySpec != nil {
			fileBase := filepath.Base(arraySpec.InputFile)
			maxLen := 0
			for _, token := range arraySpec.SampleArgs {
				if len(token) > maxLen {
					maxLen = len(token)
				}
			}
			for i, token := range arraySpec.SampleArgs {
				fmt.Printf("  %-*s  (arg%d from %s)\n", maxLen, token, i+1, fileBase)
			}
		}
		for i := 0; i < len(scriptArgs); i++ {
			arg := scriptArgs[i]
			fmt.Printf("  %s\n", arg)
		}
	}

	if !starts {
		return
	}
	// Action
	if jobenv.IsInsideJob() && !runSubmit {
		fmt.Printf("Action: Would run locally (in job)\n")
	} else if runInsideContainer() {
		fmt.Printf("Action: Would run locally (in container)\n")
	} else if scheduler.Enabled() && model.HasSchedulerSpecs(specs) {
		sched := scheduler.ActiveScheduler()
		if sched == nil {
			fmt.Printf("Action: Would run locally (scheduler not available)\n")
		} else {
			fmt.Printf("Action: Would submit to %s\n", sched.Kind().Type)
		}
	} else {
		if model.HasSchedulerSpecs(specs) {
			scheduler.WarnUnusable()
		}
		fmt.Printf("Action: Would run locally\n")
	}
}

// printDryRunJob prints the settings of the job a run would submit: its name, logs, array, dependencies and mail.
func printDryRunJob(originScript string, specs *model.ScriptSpecs, arraySpec *model.ArraySpec) {
	fmt.Printf("%s\n", utils.StyleTitle("Job control:"))
	scriptBase := strings.TrimSuffix(filepath.Base(originScript), filepath.Ext(originScript))
	if specs.Control.JobName != "" {
		fmt.Printf("  Name:       %s\n", specs.Control.JobName)
	} else {
		fmt.Printf("  Name:       %s (default)\n", scriptBase)
	}
	if specs.Control.WorkDir != "" {
		fmt.Printf("  WorkDir:    %s\n", specs.Control.WorkDir)
	} else {
		fmt.Printf("  WorkDir:    . (default)\n")
	}
	if specs.Control.Account != "" {
		fmt.Printf("  Account:    %s\n", specs.Control.Account)
	}
	if specs.Control.Partition != "" {
		fmt.Printf("  Partition:  %s\n", specs.Control.Partition)
	}
	if nodes := specs.Control.ExcludedNodes(); len(nodes) > 0 {
		fmt.Printf("  Excluded:   %s\n", strings.Join(nodes, ","))
	}
	fileBase := filepath.Join(runLogsDir(specs), scriptBase+"_<timestamp>")
	defaultOut := fileBase + ".log"
	switch {
	case arraySpec != nil:
		for _, l := range arrayLogs(fileBase, separateLogs(specs)) {
			fmt.Printf("  %-11s %s\n", l.label+":", l.path)
		}
	case specs.Control.Stdout != "":
		fmt.Printf("  Stdout:     %s\n", specs.Control.AbsStdout())
		defaultOut = specs.Control.AbsStdout()
	default:
		fmt.Printf("  Stdout:     %s (default)\n", defaultOut)
	}
	switch {
	case arraySpec != nil:
	case specs.Control.Stderr != "":
		fmt.Printf("  Stderr:     %s\n", specs.Control.AbsStderr())
	default:
		fmt.Printf("  Stderr:     %s (default)\n", defaultOut)
	}

	if arraySpec != nil {
		arrayLine := fmt.Sprintf("  Array:      %d subjobs from %s", arraySpec.Count, arraySpec.InputFile)
		if arraySpec.Limit > 0 {
			arrayLine += fmt.Sprintf(" (max %d concurrent)", arraySpec.Limit)
		}
		fmt.Println(arrayLine)
	}
	if len(runAfterOK) > 0 {
		fmt.Printf("  AfterOK:    %s\n", strings.Join(splitJobIDs(runAfterOK), ":"))
	}
	if len(runAfterNotOK) > 0 {
		fmt.Printf("  AfterNotOK: %s\n", strings.Join(splitJobIDs(runAfterNotOK), ":"))
	}
	if len(runAfterAny) > 0 {
		fmt.Printf("  AfterAny:   %s\n", strings.Join(splitJobIDs(runAfterAny), ":"))
	}

	// Email Notifications
	var events []string
	if specs.Control.EmailOnBegin {
		events = append(events, "BEGIN")
	}
	if specs.Control.EmailOnEnd {
		events = append(events, "END")
	}
	if specs.Control.EmailOnFail {
		events = append(events, "FAIL")
	}
	if len(events) > 0 {
		mailStr := strings.Join(events, ",")
		if specs.Control.MailUser != "" {
			mailStr += " to " + specs.Control.MailUser
		}
		fmt.Printf("  Mail:       %s\n", mailStr)
	}
}

// buildArraySpec reads and validates the array input file, returning an ArraySpec.
//   - All non-empty lines must shell-split into the same number of tokens.
//   - Returns nil when --array was not provided.
func buildArraySpec() (*model.ArraySpec, error) {
	if runArray == "" {
		return nil, nil
	}
	absFile, err := filepath.Abs(runArray)
	if err != nil {
		return nil, fmt.Errorf("--array: cannot resolve path %q: %w", runArray, err)
	}
	data, err := os.ReadFile(absFile)
	if err != nil {
		return nil, fmt.Errorf("--array: cannot read input file %q: %w", absFile, err)
	}
	var sampleArgs []string
	expectedArgCount, firstLine := -1, 0
	count := 0
	var blankLines []int
	for lineNum, line := range strings.Split(strings.TrimRight(string(data), "\r\n"), "\n") {
		line = strings.TrimRight(line, "\r") // strip \r from Windows line endings
		if strings.TrimSpace(line) == "" {
			blankLines = append(blankLines, lineNum+1)
			continue
		}
		count++
		tokens := jobscript.SplitArrayLine(line)
		if expectedArgCount == -1 {
			expectedArgCount, firstLine = len(tokens), lineNum+1
			sampleArgs = tokens
		} else if len(tokens) != expectedArgCount {
			return nil, fmt.Errorf("--array: every line needs the same number of arguments: line %d has %d, line %d has %d",
				firstLine, expectedArgCount, lineNum+1, len(tokens))
		}
	}
	if count == 0 {
		return nil, fmt.Errorf("--array: input file %q is empty", absFile)
	}
	return &model.ArraySpec{
		InputFile:  absFile,
		Count:      count,
		Limit:      runArrayLimit,
		ArgCount:   expectedArgCount,
		SampleArgs: sampleArgs,
		BlankLines: blankLines,
	}, nil
}

// getRanks returns the total number of MPI ranks using the priority chain:
// JobResources > ScriptSpec > Defaults. (Skipped when the directives could not be parsed)
func getRanks(specs *model.ScriptSpecs) int {
	if specs == nil || specs.Spec == nil {
		return 1
	}
	return effectiveResourceSpec(specs).GetRanks()
}

// detectMpi returns the full path of the first mpiexec on PATH that belongs to an MPI, and false when there is none.
// PBS puts an mpiexec of its own on PATH, which only starts another one, so it is passed over.
func detectMpi() (string, bool) {
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		path, err := osexec.LookPath(filepath.Join(dir, "mpiexec"))
		if err == nil && filepath.IsAbs(path) && !isPbsMpiexec(path) {
			return path, true
		}
	}
	return "", false
}

// isPbsMpiexec reports whether the file at path is the script PBS ships as mpiexec, known by its own error message.
func isPbsMpiexec(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	data, _ := io.ReadAll(io.LimitReader(f, 64<<10))
	return bytes.HasPrefix(data, []byte("#!")) && bytes.Contains(data, []byte("no non-PBS mpiexec"))
}

// submittedFlagArgs is what a submitted run's command repeats: the flags typed, and the usage flag when record_usage names run.
func submittedFlagArgs(fs *pflag.FlagSet) []string {
	return append(forwardedFlagArgs(fs), usage.JobFlags(usage.KindRun, runUsage)...)
}

// forwardedFlagArgs returns the flags given on the command line that a submitted job must run with, as shell words.
//   - A submitted job runs `condatainer run` again on the compute node, so a flag left out of that command is lost there.
//   - Every flag that was set is forwarded, except the job flags, which the generated job script carries.
//   - --project is forwarded as the absolute project root, since the job starts in the directory the command was run from, which need not be in the project.
func forwardedFlagArgs(fs *pflag.FlagSet) []string {
	var args []string
	fs.VisitAll(func(fl *pflag.Flag) {
		if !fl.Changed || runFlagUses[fl.Name] != runFlagContainer {
			return
		}
		if fl.Name == "slot" || fl.Name == usage.Flag {
			return
		}
		if fl.Name == "project" {
			if projectRootFlag != "" {
				args = append(args, "--project="+utils.ShellQuote(projectRootFlag))
			}
			return
		}
		values := []string{fl.Value.String()}
		if list, ok := fl.Value.(pflag.SliceValue); ok {
			values = list.GetSlice()
		}
		for _, v := range values {
			args = append(args, "--"+fl.Name+"="+utils.ShellQuote(v))
		}
	})
	return args
}

// buildMpiRunCommand returns the shell command to embed in the job script.
//   - When ntasks > 1 it requires mpiexec in PATH and wraps the condatainer run invocation with the full mpiexec path so compute nodes don't need a matching PATH.
//   - Returns an error when ntasks > 1 but mpiexec cannot be found.
//   - The user is responsible for installing the same MPI version inside the container.
func buildMpiRunCommand(contentScript string, containerFlags, scriptArgs []string, specs *model.ScriptSpecs, prependArrayArgs bool) (string, error) {
	runCmd := utils.SelfCommand() + " run"
	if len(containerFlags) > 0 {
		runCmd += " " + strings.Join(containerFlags, " ")
	}
	runCmd += " " + utils.ShellWord(contentScript)
	if prependArrayArgs {
		runCmd += " " + jobscript.ArrayArgs
	}
	if len(scriptArgs) > 0 {
		quoted := make([]string, len(scriptArgs))
		for i, a := range scriptArgs {
			quoted[i] = utils.ShellQuote(a)
		}
		runCmd += " " + strings.Join(quoted, " ")
	}
	if getRanks(specs) <= 1 {
		return runCmd, nil
	}
	mpiexecPath, ok := detectMpi()
	if !ok {
		return "", fmt.Errorf("%d ranks need mpiexec, which is not on PATH", getRanks(specs))
	}
	utils.PrintDebug("Detected mpiexec: %s", mpiexecPath)
	return fmt.Sprintf("%s -n %d %s", utils.ShellWord(mpiexecPath), getRanks(specs), runCmd), nil
}

// maxRunNameSuffix is the last -N a run's file name takes before the submit fails.
const maxRunNameSuffix = 99

// createRunJobScript writes a run's job script under base, else base-2, base-3, ..., whichever is free first.
//   - A name is taken by creating its script, so two runs of one script in the same second never share one.
//   - control is reset before each try, since writing a script sets its log paths from the name.
func createRunJobScript(create func(name string) (string, error), base string, control *model.RuntimeConfig) (path, name string, err error) {
	saved := *control
	name = base
	for i := 2; ; i++ {
		*control = saved
		path, err = create(name)
		if !errors.Is(err, os.ErrExist) || i > maxRunNameSuffix {
			return path, name, err
		}
		name = fmt.Sprintf("%s-%d", base, i)
	}
}

// detectNativeArrayDirective returns a non-empty string describing a native scheduler
// array directive found in specs, or "" if none. Used to detect conflicts when the
// --array CLI flag is also in use.
func detectNativeArrayDirective(specs *model.ScriptSpecs) string {
	if specs == nil {
		return ""
	}
	for _, f := range specs.RemainingFlags {
		// SLURM: --array=N-M  --array N-M  -a N-M  -a=N-M
		if strings.HasPrefix(f, "--array") || strings.HasPrefix(f, "-a=") ||
			f == "-a" || strings.HasPrefix(f, "-a ") {
			return f
		}
		// PBS: -J N-M (PBS job-name flag is -N, not -J)
		if strings.HasPrefix(f, "-J ") || strings.HasPrefix(f, "-J\t") ||
			strings.HasPrefix(f, "-J=") {
			return f
		}
	}
	// LSF: -J name[N-M] — array range embedded in job name with brackets
	if strings.Contains(specs.Control.JobName, "[") {
		return fmt.Sprintf("-J %s", specs.Control.JobName)
	}
	return ""
}

// submitRunJob creates and submits a scheduler job to run the script.
// contentScript is the bash script containing the #DEP and container headers — for HTCondor this is the
// executable referenced in the .sub file, for other schedulers it equals scriptPath.
func submitRunJob(ctx context.Context, sched model.Client, originScriptPath, contentScript string, specs *model.ScriptSpecs, deps []model.Dependency, containerFlags, scriptArgs []string, arraySpec *model.ArraySpec) error {
	// Capture separate-output intent before WriteJobScript overrides Stdout/Stderr to /dev/null
	arraySeparateOutput := separateLogs(specs)

	// Determine log directory - use spec's Stdout path if set, otherwise the submit directory
	logsDir := runLogsDir(specs)

	// Ensure logs directory exists. MkdirAllShared so a group-shared logs dir (2775,
	// e.g. set via config for a lab-wide run) is group-readable/writable for reviewers.
	if err := utils.MkdirAllShared(logsDir); err != nil {
		return fmt.Errorf("failed to create logs directory %s: %w", logsDir, err)
	}

	// Build the condatainer run command pointing at the bash script.
	// When the user provided a .sub file, contentScript is the executable .sh — the submitted
	// job must re-invoke condatainer run on the bash script, not the submit file.
	runCommand, err := buildMpiRunCommand(contentScript, containerFlags, scriptArgs, specs, arraySpec != nil)
	if err != nil {
		utils.PrintError("%v", err)
		return err
	}

	// The proxy tunnels through the login node, which a job submitted from a job inherits. With none known, no proxy starts.
	if scheduler.ProxyPerJob(scheduler.ProxyRun) {
		specs.ProxyVia = jobscript.LoginNode()
	}

	// Generate names: short name for job, timestamped name for files
	baseName := filepath.Base(originScriptPath)
	ext := filepath.Ext(baseName)
	nameWithoutExt := strings.TrimSuffix(baseName, ext)
	timestamp := time.Now().Format("20060102_150405")
	fileBaseName := fmt.Sprintf("%s_%s", nameWithoutExt, timestamp)

	// Set job name if not already set in script (short name for squeue)
	if specs.Control.JobName == "" {
		specs.Control.JobName = nameWithoutExt
	}

	// Collect all dep IDs for JobSpec metadata (DepJobIDs is afterok-only build chain field)
	var allDepIDs []string
	for _, dep := range deps {
		allDepIDs = append(allDepIDs, dep.JobIDs...)
	}

	jobSpec := &model.JobSpec{
		Command:    runCommand,
		Specs:      specs,
		DepJobIDs:  allDepIDs,
		Array:      arraySpec,
		UniqueName: true,
	}

	// Create the job script in the same directory as logs, under a name no other run holds
	jobScriptPath, fileBaseName, err := createRunJobScript(func(name string) (string, error) {
		jobSpec.Name = name
		return scheduler.WriteJobScript(sched.Kind(), jobSpec, logsDir)
	}, fileBaseName, &specs.Control)
	if err != nil {
		return fmt.Errorf("failed to create job script: %w", err)
	}

	// Submit the job with typed dependencies
	jobID, err := sched.Submit(ctx, jobScriptPath, deps)
	if err != nil {
		return fmt.Errorf("failed to submit job: %w", err)
	}

	fmt.Fprintln(os.Stdout, jobID)
	if len(deps) > 0 {
		var depSummary []string
		for _, dep := range deps {
			depSummary = append(depSummary, fmt.Sprintf("%s(%s)", dep.Type, strings.Join(dep.JobIDs, ",")))
		}
		utils.PrintSuccess("Submitted %s job %s for %s (after: %s)", sched.Kind().Type, jobID, originScriptPath, strings.Join(depSummary, " "))
	} else {
		utils.PrintSuccess("Submitted %s job %s for %s", sched.Kind().Type, jobID, originScriptPath)
	}

	if arraySpec != nil {
		safeName := strings.ReplaceAll(fileBaseName, "/", "--")
		for _, l := range arrayLogs(filepath.Join(logsDir, safeName), arraySeparateOutput) {
			utils.PrintMessage("%s => %s", l.label, l.path)
		}
	} else {
		stdoutPath := jobSpec.Specs.Control.AbsStdout()
		stderrPath := jobSpec.Specs.Control.AbsStderr()
		if stdoutPath != "" {
			if stderrPath == "" || stdoutPath == stderrPath {
				utils.PrintMessage("Stdout & Stderr => %s", stdoutPath)
			} else {
				utils.PrintMessage("Stdout => %s", stdoutPath)
				utils.PrintMessage("Stderr => %s", stderrPath)
			}
		}
	}

	return nil
}

// runLogsDir is where a run job's logs go: the directory of its stdout, else the submit directory.
func runLogsDir(specs *model.ScriptSpecs) string {
	if specs.Control.Stdout != "" {
		return filepath.Dir(specs.Control.AbsStdout())
	}
	return submitDir()
}

// separateLogs reports whether a job's stderr goes to a file of its own.
func separateLogs(specs *model.ScriptSpecs) bool {
	return specs.Control.Stderr != "" && specs.Control.Stderr != specs.Control.Stdout
}

// logPattern is a kind of log and the pattern its files match.
type logPattern struct{ label, path string }

// arrayLogs are the logs of an array job, which writes one file for each line of the array file. base is their common path.
func arrayLogs(base string, separate bool) []logPattern {
	if separate {
		return []logPattern{{"Stdout", base + "_*.out"}, {"Stderr", base + "_*.err"}}
	}
	return []logPattern{{"Logs", base + "_*.log"}}
}

// submitDir is where a run job's logs go when -o is not given.
func submitDir() string {
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return "."
}
