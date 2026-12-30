package cmd

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	ui "github.com/condatainer/condatainer/cmd/internal/ui"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/runtime/apptainer"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/settings"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
	"github.com/spf13/cobra"
)

var helperRunCmd = &cobra.Command{
	Use:   "run [flags] <name> [run-flags...]",
	Short: "Start a helper",
	Long: `Start a helper in a job, or on this machine when there is no scheduler.

- It shows the settings and asks before it starts.
- It returns once the job is submitted. ` + "`helper status <name>`" + ` shows the link.
- ` + "`helper run <name> -h`" + ` lists the slots and parameters of a helper.
- ` + "`helper config <name>`" + ` saves settings for every start.
- The job installs missing overlays. Data overlays you create first.`,
	Example: `  condatainer helper run code-server
  condatainer helper run code-server -h
  condatainer helper run rstudio-server --cpu 8 --mem 32G
  condatainer helper run rstudio-server --slot r=r/4.4 -e env.img
  condatainer helper run rstudio-server --rerun 1  # As the last run did`,
	Args: func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 {
			return errors.New("give a helper name")
		}
		return nil
	},
	SilenceUsage:      true,
	RunE:              runHelperRun,
	ValidArgsFunction: completeHelperScripts,
}

type postScriptHelperFlags struct {
	cpusSet      bool
	cpus         int
	memSet       bool
	mem          string
	timeSet      bool
	time         string
	gpuSet       bool
	gpu          string
	envSet       bool
	env          string
	overlaySet   bool
	overlays     []string
	slotSet      bool
	slots        []string
	paramSet     bool
	params       []string
	cwdSet       bool
	cwd          string
	accountSet   bool
	account      string
	partitionSet bool
	partition    string
	excludeSet   bool
	exclude      []string
	rerunSet     bool
	rerun        string
	yesSet       bool
	noProjectSet bool
	waitSet      bool
	noSubmitSet  bool
}

func init() {
	settings.AddSwitch(helperRunCmd.Flags(), "scheduler.submit_job", "no-submit", "false", settings.Usage("Disable job submission (run locally)"))
	// Shown once, with the flags after the name.
	_ = helperRunCmd.Flags().MarkHidden("no-submit")

	// Stop flag parsing after the first positional argument so helper-specific flags
	// (e.g. -c/--cpu) are passed through to parsePostScriptHelperFlags rather than cobra.
	helperRunCmd.Flags().SetInterspersed(false)

	// Usage: the flags before the name, then the flags after it, which are read by hand.
	helperRunCmd.SetUsageFunc(func(cmd *cobra.Command) error {
		out := cmd.OutOrStderr()
		fmt.Fprintf(out, "Usage:\n  %s\n", cmd.UseLine())
		if cmd.HasExample() {
			fmt.Fprintf(out, "\nExamples:\n%s\n", cmd.Example)
		}
		fmt.Fprintf(out, "\nFlags:\n%s\n", wrappedFlagUsages(cmd.LocalFlags()))
		helper.PrintRunFlags(out, nil)
		if cmd.HasAvailableInheritedFlags() {
			fmt.Fprintf(out, "\nGlobal Flags:\n%s", wrappedFlagUsages(cmd.InheritedFlags()))
		}
		return nil
	})
}

func parsePostScriptHelperFlags(args []string) (postScriptHelperFlags, []string, error) {
	var flags postScriptHelperFlags
	var passthrough []string

	valueFor := func(name string, i *int, inline string, hasInline bool) (string, error) {
		if hasInline {
			return inline, nil
		}
		*i = *i + 1
		if *i >= len(args) {
			return "", fmt.Errorf("flag %s requires a value", name)
		}
		return args[*i], nil
	}

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			passthrough = append(passthrough, args[i:]...)
			break
		}

		if strings.HasPrefix(arg, "--") {
			name, val, hasVal := strings.Cut(arg, "=")
			switch name {
			case "--cpu":
				v, err := valueFor(name, &i, val, hasVal)
				if err != nil {
					return flags, nil, err
				}
				n, err := parsePositiveIntFlag(name, v)
				if err != nil {
					return flags, nil, err
				}
				flags.cpusSet = true
				flags.cpus = n
			case "--mem":
				v, err := valueFor(name, &i, val, hasVal)
				if err != nil {
					return flags, nil, err
				}
				flags.memSet = true
				flags.mem = v
			case "--time":
				v, err := valueFor(name, &i, val, hasVal)
				if err != nil {
					return flags, nil, err
				}
				flags.timeSet = true
				flags.time = v
			case "--gpu":
				v, err := valueFor(name, &i, val, hasVal)
				if err != nil {
					return flags, nil, err
				}
				flags.gpuSet = true
				flags.gpu = v
			case "--env-overlay":
				v, err := valueFor(name, &i, val, hasVal)
				if err != nil {
					return flags, nil, err
				}
				flags.envSet = true
				flags.env = v
			case "--overlay":
				v, err := valueFor(name, &i, val, hasVal)
				if err != nil {
					return flags, nil, err
				}
				flags.overlaySet = true
				flags.overlays = append(flags.overlays, v)
			case "--slot":
				v, err := valueFor(name, &i, val, hasVal)
				if err != nil {
					return flags, nil, err
				}
				flags.slotSet = true
				flags.slots = append(flags.slots, v)
			case "--param":
				v, err := valueFor(name, &i, val, hasVal)
				if err != nil {
					return flags, nil, err
				}
				flags.paramSet = true
				flags.params = append(flags.params, v)
			case "--cwd":
				v, err := valueFor(name, &i, val, hasVal)
				if err != nil {
					return flags, nil, err
				}
				flags.cwdSet = true
				flags.cwd = v
			case "--account":
				v, err := valueFor(name, &i, val, hasVal)
				if err != nil {
					return flags, nil, err
				}
				flags.accountSet = true
				flags.account = v
			case "--partition":
				v, err := valueFor(name, &i, val, hasVal)
				if err != nil {
					return flags, nil, err
				}
				flags.partitionSet = true
				flags.partition = v
			case "--exclude-nodes":
				v, err := valueFor(name, &i, val, hasVal)
				if err != nil {
					return flags, nil, err
				}
				names := splitNodeFlag(v)
				if err := scheduler.ValidateNodeNames(names); err != nil {
					return flags, nil, fmt.Errorf("flag %s: %w", name, err)
				}
				flags.excludeSet = true
				flags.exclude = names
			case "--rerun":
				v, err := valueFor(name, &i, val, hasVal)
				if err != nil {
					return flags, nil, err
				}
				flags.rerunSet = true
				flags.rerun = v
			case "--yes":
				if hasVal {
					return flags, nil, fmt.Errorf("flag %s does not take a value", name)
				}
				flags.yesSet = true
			case "--no-project":
				if hasVal {
					return flags, nil, fmt.Errorf("flag %s does not take a value", name)
				}
				flags.noProjectSet = true
			case "--wait":
				if hasVal {
					return flags, nil, fmt.Errorf("flag %s does not take a value", name)
				}
				flags.waitSet = true
			case "--no-submit":
				if hasVal {
					return flags, nil, fmt.Errorf("flag %s does not take a value", name)
				}
				flags.noSubmitSet = true
			default:
				passthrough = append(passthrough, arg)
			}
			continue
		}

		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			name := arg[:2]
			attached := arg[2:]
			hasAttached := attached != ""
			switch name {
			case "-c":
				v, err := valueFor(name, &i, attached, hasAttached)
				if err != nil {
					return flags, nil, err
				}
				n, err := parsePositiveIntFlag(name, v)
				if err != nil {
					return flags, nil, err
				}
				flags.cpusSet = true
				flags.cpus = n
			case "-m":
				v, err := valueFor(name, &i, attached, hasAttached)
				if err != nil {
					return flags, nil, err
				}
				flags.memSet = true
				flags.mem = v
			case "-t":
				v, err := valueFor(name, &i, attached, hasAttached)
				if err != nil {
					return flags, nil, err
				}
				flags.timeSet = true
				flags.time = v
			case "-g":
				v, err := valueFor(name, &i, attached, hasAttached)
				if err != nil {
					return flags, nil, err
				}
				flags.gpuSet = true
				flags.gpu = v
			case "-e":
				v, err := valueFor(name, &i, attached, hasAttached)
				if err != nil {
					return flags, nil, err
				}
				flags.envSet = true
				flags.env = v
			case "-o":
				v, err := valueFor(name, &i, attached, hasAttached)
				if err != nil {
					return flags, nil, err
				}
				flags.overlaySet = true
				flags.overlays = append(flags.overlays, v)
			case "-y":
				if hasAttached {
					passthrough = append(passthrough, arg)
					break
				}
				flags.yesSet = true
			case "-w":
				v, err := valueFor(name, &i, attached, hasAttached)
				if err != nil {
					return flags, nil, err
				}
				flags.cwdSet = true
				flags.cwd = v
			case "-A":
				v, err := valueFor(name, &i, attached, hasAttached)
				if err != nil {
					return flags, nil, err
				}
				flags.accountSet = true
				flags.account = v
			case "-p":
				v, err := valueFor(name, &i, attached, hasAttached)
				if err != nil {
					return flags, nil, err
				}
				flags.partitionSet = true
				flags.partition = v
			default:
				passthrough = append(passthrough, arg)
			}
			continue
		}

		passthrough = append(passthrough, arg)
	}

	return flags, passthrough, nil
}

func parsePositiveIntFlag(name, value string) (int, error) {
	n, err := strconv.Atoi(value)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("invalid %s value %q", name, value)
	}
	return n, nil
}

func runHelperRun(cmd *cobra.Command, args []string) error {
	refuseInsideJob(cmd)
	scriptName := args[0]
	scriptArgs := args[1:]

	// Intercept -h/--help in the remaining args to show helper-specific usage.
	for _, a := range scriptArgs {
		if a == "-h" || a == "--help" {
			scriptPath, findErr := config.FindHelperScript(scriptName)
			if findErr != nil {
				return helper.NotFound(scriptName)
			}
			return showHelperHelp(scriptName, scriptPath)
		}
	}

	postFlags, scriptArgs, err := parsePostScriptHelperFlags(scriptArgs)
	if err != nil {
		return err
	}
	if len(scriptArgs) > 0 {
		return fmt.Errorf("unknown argument %s", scriptArgs[0])
	}
	given, err := helper.ParseParamValues(postFlags.params)
	if err != nil {
		return err
	}
	if postFlags.yesSet {
		utils.YesMode = true
	}

	scriptPath, err := config.FindHelperScript(scriptName)
	if err != nil {
		cmd.SilenceUsage = true
		return helper.NotFound(scriptName)
	}

	// Check apptainer is available.
	if _, err := apptainer.Resolve(apptainer.Need{Overlays: true}); err != nil {
		cmd.SilenceUsage = true
		ExitWithError("apptainer is required to run helper scripts: %v", err)
	}

	overrides, err := resourceOverrides(postFlags)
	if err != nil {
		return err
	}
	cwd := ""
	if postFlags.cwdSet {
		abs, err := filepath.Abs(postFlags.cwd)
		if err != nil {
			return fmt.Errorf("invalid --cwd path %q: %w", postFlags.cwd, err)
		}
		cwd = abs
	}
	h, err := helperscript.Read(scriptPath)
	if err != nil {
		return err
	}

	opts := helper.RunOptions{ScriptPath: scriptPath, ScriptName: scriptName}
	if postFlags.rerunSet {
		past, err := helper.FindRerun(scriptName, postFlags.rerun)
		if err != nil {
			return err
		}
		if cwd != "" {
			moved := *past
			moved.CWD = cwd
			past = &moved
		}
		helper.ApplyHistoryRun(&opts, past)
	}
	applyRunFlags(&opts, postFlags, overrides, cwd, given)

	ctx := cmd.Context()
	cmd.SilenceUsage = true

	serverPort := config.GetRunningServerPort()
	running, _ := helper.RunningHelpers(scriptName)
	if helper.SingletonBlocked(h, running) {
		for _, r := range running {
			helper.RecordStartReady(r)
		}
		return ui.SingletonRunning(scriptName, running, serverPort)
	}

	// When -e is unset, look in cwd (preferring env-$USER.img over env.img).
	// An explicit -e value is used literally; -e - opts out.
	if !postFlags.envSet && (opts.EnvImg == "" || opts.EnvImg == "env.img") {
		resolvedCwd := opts.CWD
		if resolvedCwd == "" {
			resolvedCwd, _ = os.Getwd()
		}
		if opts.EnvImg, err = helper.FolderEnv(ctx, opts.EnvImg, resolvedCwd, opts.NoProject); err != nil {
			return err
		}
	}

	saved, _ := helper.LoadHelperConfig(scriptName)
	savedKeys := helper.ApplySavedDefaults(h, saved, &opts)

	plan, err := helper.PlanRun(ctx, opts)
	if plan != nil && (err == nil || shownInTable(err)) {
		ui.PrintLaunchSpec(os.Stdout, plan, err, savedKeys, terminalWidth())
	}
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return helperRunRefusal(plan, err, serverPort)
	}

	start, err := askToStart(ctx)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}
	if !start {
		utils.PrintMessage("Not started.")
		return nil
	}

	// Execute: submit to scheduler or run headless.
	helperID, err := helper.ExecutePlan(ctx, plan)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}

	// Only a run that started needs the dashboard. Its port is part of the link --wait shows.
	if plan.NeedsServer() {
		helper.EnsureServer()
	}

	if !postFlags.waitSet {
		utils.PrintMessage("Started %s. Its link is shown by `condatainer helper status %s`.", helperID, scriptName)
		return nil
	}
	if err := ui.MonitorHelper(ctx, helperID); err != nil {
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}
	return nil
}

// askToStart is whether to start after the table: always with -y, never without a terminal to ask, else the answer to `Start? [Y/n]`.
func askToStart(ctx context.Context) (bool, error) {
	if utils.ShouldAnswerYes() {
		return true, nil
	}
	if !utils.IsInteractiveShell() {
		return false, errors.New("not started: there is no terminal to ask, use -y to start")
	}
	return ui.ConfirmStart(ctx)
}

// resourceOverrides is the resources the flags set, or nil when they set none.
func resourceOverrides(f postScriptHelperFlags) (*scheduler.ResourceSpec, error) {
	if !f.cpusSet && !f.memSet && !f.timeSet && !f.gpuSet {
		return nil, nil
	}
	overrides := &scheduler.ResourceSpec{}
	if f.cpusSet {
		overrides.CpusPerRank = f.cpus
	}
	if f.memSet {
		mb, err := units.ParseSizeInput(f.mem)
		if err != nil {
			return nil, fmt.Errorf("invalid --mem value %q: %w", f.mem, err)
		}
		overrides.MemPerNodeMB = mb
	}
	if f.timeSet {
		d, err := units.ParseTimeInput(f.time)
		if err != nil {
			return nil, fmt.Errorf("invalid --time value %q: %w", f.time, err)
		}
		overrides.Time = d
	}
	if f.gpuSet {
		gpu, err := scheduler.ParseGPU(f.gpu)
		if err != nil {
			return nil, fmt.Errorf("invalid --gpu value %q: %w", f.gpu, err)
		}
		overrides.Gpu = gpu
	}
	return overrides, nil
}

// applyRunFlags lays the flags given over opts, so a flag wins over a value a rerun set.
//   - A resource flag sets that resource only. -o replaces the overlays. A --slot or --param replaces the one of its name.
//   - -e - clears the env overlay.
func applyRunFlags(opts *helper.RunOptions, f postScriptHelperFlags, overrides *scheduler.ResourceSpec, cwd string, params map[string]string) {
	if overrides != nil {
		if opts.Resources == nil {
			opts.Resources = &scheduler.ResourceSpec{}
		}
		opts.Resources.Override(overrides)
	}
	if f.cwdSet {
		opts.CWD = cwd
	}
	if f.envSet {
		opts.EnvImg = f.env
		if f.env == "-" {
			opts.EnvImg = ""
		}
	}
	if f.overlaySet {
		opts.Overlays = f.overlays
	}
	if f.slotSet {
		named := map[string]bool{}
		for _, v := range f.slots {
			name, _, _ := strings.Cut(v, "=")
			named[strings.TrimSpace(name)] = true
		}
		var kept []string
		for _, v := range opts.Slots {
			if name, _, _ := strings.Cut(v, "="); !named[strings.TrimSpace(name)] {
				kept = append(kept, v)
			}
		}
		opts.Slots = append(kept, f.slots...)
	}
	if len(params) > 0 {
		if opts.Params == nil {
			opts.Params = map[string]string{}
		}
		maps.Copy(opts.Params, params)
	}
	if f.accountSet {
		opts.Account = f.account
	}
	if f.partitionSet {
		opts.Partition = f.partition
	}
	if f.excludeSet {
		opts.ExcludeNodes = append([]string{}, f.exclude...)
	}
	if f.noProjectSet {
		opts.NoProject = true
	}
	if f.noSubmitSet {
		opts.NoSubmit = true
	}
}

// shownInTable reports whether the launch table shows the problem err names, in the row it belongs to.
func shownInTable(err error) bool {
	var values *helper.ErrMissingValues
	var envMissing *helper.ErrEnvMissing
	var inUse *helper.ErrEnvInUse
	var lacking *helper.ErrMissingPackages
	return errors.As(err, &values) || errors.As(err, &envMissing) || errors.As(err, &inUse) || errors.As(err, &lacking)
}

// helperRunRefusal is the error a failed plan prints. It says what is missing and no command.
// Each kind of missing value and a missing env is an error of its own: all but the last are printed here, and the last is returned.
func helperRunRefusal(plan *helper.RunPlan, err error, serverPort int) error {
	var values *helper.ErrMissingValues
	var singleton *helper.ErrSingletonRunning
	var inUse *helper.ErrEnvInUse
	var envMissing *helper.ErrEnvMissing
	var lacking *helper.ErrMissingPackages
	cwd, name := "", ""
	if plan != nil {
		cwd, name = plan.Options.CWD, plan.Options.ScriptName
	}
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	switch {
	case errors.As(err, &values):
		lines := missingValuesLines(values)
		if values.Env != nil {
			lines = append(lines, envMissingMessage(name, cwd, values.Env))
		}
		for _, line := range lines[:len(lines)-1] {
			utils.PrintError("%s", line)
		}
		return errors.New(lines[len(lines)-1])
	case errors.As(err, &singleton):
		return ui.SingletonRunning(name, singleton.Existing, serverPort)
	case errors.As(err, &inUse) && inUse.Helper != nil:
		return fmt.Errorf("environment overlay %s is in use by helper %s", pathRelativeTo(cwd, inUse.Path), inUse.Helper.ID)
	case errors.As(err, &inUse):
		return fmt.Errorf("environment overlay %s is in use", pathRelativeTo(cwd, inUse.Path))
	case errors.Is(err, helper.ErrNoWalltime):
		return fmt.Errorf("%w: give one with --time", err)
	case errors.As(err, &envMissing):
		return errors.New(envMissingMessage(name, cwd, envMissing))
	case errors.As(err, &lacking):
		return errors.New(lackingMessage(name, cwd, lacking))
	}
	return err
}

// missingValuesLines is one line for the slots with no value and one for the parameters: "slots r, py missing".
func missingValuesLines(m *helper.ErrMissingValues) []string {
	var lines []string
	if len(m.Slots) > 0 {
		names := make([]string, len(m.Slots))
		for i, d := range m.Slots {
			names[i] = d.Name
		}
		lines = append(lines, plural("slot", len(names))+" "+strings.Join(names, ", ")+" missing")
	}
	if len(m.Params) > 0 {
		names := make([]string, len(m.Params))
		for i, p := range m.Params {
			names[i] = p.Name
		}
		lines = append(lines, plural("parameter", len(names))+" "+strings.Join(names, ", ")+" missing")
	}
	return lines
}

func plural(word string, n int) string {
	if n == 1 {
		return word
	}
	return word + "s"
}

// envMissingMessage says what a helper that needs a writable env overlay found and what is missing, with each package it needs.
func envMissingMessage(name, cwd string, e *helper.ErrEnvMissing) string {
	var sb strings.Builder
	if e.Snapshot != "" {
		fmt.Fprintf(&sb, "%s needs a writable environment overlay\n", name)
		fmt.Fprintf(&sb, "  found:    %s, read-only\n", pathRelativeTo(cwd, e.Snapshot))
		fmt.Fprintf(&sb, "  missing:  %s, the writable layer on top of %s", pathRelativeTo(cwd, e.Path), filepath.Base(e.Snapshot))
	} else {
		fmt.Fprintf(&sb, "%s needs a writable environment overlay, and %s is not found", name, pathRelativeTo(cwd, e.Path))
	}
	if len(e.Packages) > 0 {
		lines := packageLines(e.Packages, e.Snapshot != "")
		sb.WriteString("\n  packages: ")
		sb.WriteString(strings.Join(lines, "\n            "))
	}
	return sb.String()
}

// lackingMessage names an env overlay that lacks packages the helper needs, and lists every package with its status.
func lackingMessage(name, cwd string, e *helper.ErrMissingPackages) string {
	lines := packageLines(e.Statuses, true)
	return fmt.Sprintf("environment overlay %s lacks packages %s needs\n  %s", pathRelativeTo(cwd, e.EnvImg), name, strings.Join(lines, "\n  "))
}

// packageLines writes each package as its name and range, and with status each version found, aligned.
func packageLines(statuses []helper.PackageStatus, withStatus bool) []string {
	specs := make([]string, len(statuses))
	width := 0
	for i, st := range statuses {
		specs[i] = st.Package.Name
		if r := helper.PackageRange(st.Package); r != "" {
			specs[i] += " " + r
		}
		width = max(width, len(specs[i]))
	}
	lines := make([]string, len(statuses))
	for i, st := range statuses {
		lines[i] = specs[i]
		if !withStatus {
			continue
		}
		status := st.Installed
		switch st.State {
		case helper.PackageAbsent:
			status = "not installed"
		case helper.PackageOutside:
			status += ", outside the range"
		}
		lines[i] = fmt.Sprintf("%-*s   %s", width, specs[i], status)
	}
	return lines
}

// relativeTo writes path as ./name when it lies under dir, and as given otherwise.
func pathRelativeTo(dir, path string) string {
	if rel, err := filepath.Rel(dir, path); err == nil && filepath.IsAbs(path) && !strings.HasPrefix(rel, "..") {
		return "./" + rel
	}
	return path
}

func showHelperHelp(scriptName, scriptPath string) error {
	h, err := helperscript.Read(scriptPath)
	if err != nil {
		return err
	}
	h.Slots = helper.SlotsAt(h.Slots, "")
	helper.PrintHelperUsage(os.Stdout, scriptName, h, helper.ResolveHelperSpec(h), terminalWidth())
	return nil
}

// splitNodeFlag splits a comma-separated --exclude-nodes value. An empty value is an empty, non-nil list.
func splitNodeFlag(v string) []string {
	names := []string{}
	for _, n := range strings.Split(v, ",") {
		if n = strings.TrimSpace(n); n != "" {
			names = append(names, n)
		}
	}
	return names
}
