package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/condatainer/condatainer/internal/build"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/image/ext3"
	"github.com/condatainer/condatainer/internal/project"
	cntexec "github.com/condatainer/condatainer/internal/runtime/exec"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/server"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
)

// OfferRecentSessions shows active instances and recent history together, deduplicated by CWD.
//   - Active entries are tagged [PENDING], [STARTING] or [RUNNING] and carry their access URL when there is one.
//   - chosen != nil, isRunning=true: the caller prints the URL (or waits for a pending or starting job) and exits.
//   - chosen != nil, isRunning=false: the caller calls ApplyHistoryRun and continues.
//   - startNew=true: the caller continues with defaults.
func OfferRecentSessions(ctx context.Context, name string,
	running []*helper.HelperRun, serverPort int,
) (chosen *helper.HelperRun, isRunning bool, startNew bool, err error) {
	// Build a CWD→run map for quick lookup of running jobs.
	runningByCWD := make(map[string]*helper.HelperRun, len(running))
	for _, r := range running {
		runningByCWD[r.CWD] = r
	}

	// Start from recent history (up to 5 unique CWDs).
	history := helper.RecentHistoryByName(name, 5)

	// Build the display list: prefer running entry for any CWD in history.
	type entry struct {
		run       *helper.HelperRun
		isRunning bool
	}
	var entries []entry
	seenCWD := make(map[string]bool, len(history))
	for _, h := range history {
		seenCWD[h.CWD] = true
		if r, ok := runningByCWD[h.CWD]; ok {
			entries = append(entries, entry{r, true})
		} else {
			entries = append(entries, entry{h, false})
		}
	}
	// Append running jobs whose CWD wasn't in the history top-5.
	for _, r := range running {
		if !seenCWD[r.CWD] {
			entries = append(entries, entry{r, true})
		}
	}

	if len(entries) == 0 {
		return nil, false, true, nil
	}

	fmt.Printf("Recent %s sessions:\n", name)
	for i, e := range entries {
		r := e.run
		cwd := r.CWD
		if cwd == "" {
			cwd = "(default working directory)"
		}
		res := formatRunResources(r)
		if res == "" {
			res = "default resources"
		}
		age := FormatAge(time.Since(r.StartedAt))
		if e.isRunning {
			url := r.AccessURL(serverPort)
			tag, verb := RunStatusTag(r)
			fmt.Printf("  %d. %-36s  %-14s  %s %s %s ago\n", i+1, cwd, res, tag, verb, age)
			if url != "" {
				fmt.Printf("  %s\n", server.TokenLink(url))
			}
		} else {
			fmt.Printf("  %d. %-36s  %-14s  last used %s ago\n", i+1, cwd, res, age)
		}
		if slots := formatRunSlots(r); slots != "" {
			fmt.Printf("     %s\n", utils.StyleDim("slots: "+slots))
		}
	}
	fmt.Print("  n. Start new\n\n[?] Choose [")
	for i := range entries {
		fmt.Printf("%d/", i+1)
	}
	fmt.Print("n]: ")

	line, readErr := utils.ReadLineContext(ctx)
	if readErr != nil {
		return nil, false, false, readErr
	}
	if line == "" || line == "n" {
		return nil, false, true, nil
	}
	idx, convErr := strconv.Atoi(line)
	if convErr != nil || idx < 1 || idx > len(entries) {
		return nil, false, true, nil
	}
	e := entries[idx-1]
	return e.run, e.isRunning, false, nil
}

// OfferProjectReuse looks up this project's shared history for name at cwd and offers the newest combination, confirmed like OfferRecentSessions and never silently applied.
//   - Accepting sets opts.Overlays and opts.Slots. The shared history holds no parameter.
//   - It does nothing outside a project or when opts.Overlays or opts.Slots is already set: an explicit -o or --slot, or a personal match, already answered.
func OfferProjectReuse(ctx context.Context, name string, opts *helper.RunOptions) error {
	if len(opts.Overlays) > 0 || len(opts.Slots) > 0 {
		return nil
	}
	cwd := opts.CWD
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	standing, err := project.StandingAt(cwd)
	if err != nil || standing == nil {
		return nil
	}
	location, err := filepath.Rel(standing.Root, cwd)
	if err != nil {
		return nil
	}
	h, _ := helperscript.Read(opts.ScriptPath)
	distro := standing.DefaultDistro()
	used, err := helper.ListReusable(standing.Root, name, filepath.ToSlash(location), h.Slots, distro)
	if err != nil || len(used) == 0 {
		return nil
	}
	newest := used[0]
	parts := append(helper.RestoreSlots(h.Slots, newest.Slots, distro), newest.Overlays...)
	fmt.Printf("A previous %s run in this project used: %s\n", name, strings.Join(parts, ", "))
	fmt.Print("[?] Reuse it? [Y/n]: ")
	line, err := utils.ReadLineContext(ctx)
	if err != nil {
		return err
	}
	if line == "" || strings.ToLower(strings.TrimSpace(line)) == "y" {
		opts.Overlays = append([]string(nil), newest.Overlays...)
		opts.Slots = helper.RestoreSlots(h.Slots, newest.Slots, distro)
	}
	return nil
}

// ApplyHistoryRun copies a previous run's settings into opts. All values are
// pre-filled and will appear in the PromptSettings table for the user to review
// and edit before launch.
func ApplyHistoryRun(opts *helper.RunOptions, r *helper.HelperRun) {
	if r.CWD != "" {
		opts.CWD = r.CWD
	}
	if r.CPU > 0 || r.Mem != "" || r.WalltimeSecs > 0 || r.GPU != "" {
		if opts.Resources == nil {
			opts.Resources = &scheduler.ResourceSpec{}
		}
		if r.CPU > 0 {
			opts.Resources.CpusPerTask = r.CPU
		}
		if r.Mem != "" {
			if mb, err := units.ParseSizeInput(r.Mem); err == nil {
				opts.Resources.MemPerNodeMB = mb
			}
		}
		if r.WalltimeSecs > 0 {
			opts.Resources.Time = r.Walltime()
		}
		if r.GPU != "" {
			if gpu, err := scheduler.ParseGPU(r.GPU); err == nil {
				opts.Resources.Gpu = gpu
			}
		}
	}
	if r.Account != "" {
		opts.Account = r.Account
	}
	if r.Partition != "" {
		opts.Partition = r.Partition
	}
	if r.NoProject {
		opts.NoProject = true
	}
	if r.EnvOverlay != "" {
		opts.EnvImg = r.EnvOverlay
	}
	if len(r.Overlays) > 0 {
		opts.Overlays = append([]string(nil), r.Overlays...)
	}
	h, _ := helperscript.Read(opts.ScriptPath)
	if len(r.Slots) > 0 {
		// A project that cannot be read is reported by the launch.
		distro, _ := helper.SlotDistro(opts.CWD, opts.NoProject)
		opts.Slots = helper.RestoreSlots(h.Slots, r.Slots, distro)
	}
	// A recorded parameter the helper no longer declares, or a value no longer in its values=, is dropped, so the parameter takes its default.
	opts.Params = map[string]string{}
	for _, p := range h.Params {
		v, ok := r.Params[p.Name]
		if ok && (v == "" || len(p.Values) == 0 || slices.Contains(p.Values, v)) {
			opts.Params[p.Name] = v
		}
	}
}

// OfferSingletonBlocked prints an informative message and returns a non-nil error
// when a singleton helper is already running.
func OfferSingletonBlocked(name string, running []*helper.HelperRun, serverPort int) error {
	utils.PrintMessage("%s is a singleton helper and already has an active session:", name)
	for _, r := range running {
		age := FormatAge(time.Since(r.StartedAt))
		url := r.AccessURL(serverPort)
		tag, verb := RunStatusTag(r)
		utils.PrintMessage("  %s  %s  %s %s %s ago", r.ID, helper.ShortNode(r.Node), tag, verb, age)
		if url != "" {
			utils.PrintMessage("  Access:")
			utils.PrintLink(server.TokenLink(url))
		}
	}
	utils.PrintMessage("Stop the existing instance first, or use `condatainer helper` to see it.")
	return fmt.Errorf("singleton helper %s is already running", name)
}

// PromptSettings prints all settings in one combined block, then enters an edit loop where the user can type "key value" to update any field.
//   - An empty line accepts all values and continues.
//   - Pass spec=nil to skip resources.
//   - It returns the parameter values given, by flag, the saved config, a reused run or the loop, and never a default, so history records only what was given.
func PromptSettings(ctx context.Context,
	params []helperscript.Param, given, saved map[string]string,
	opts *helper.RunOptions, spec *scheduler.ResourceSpec,
) (map[string]string, error) {
	// ── resolve params: --param, then the saved config, then a reused run ─────
	result := make(map[string]string, len(params))
	for k, v := range given {
		result[k] = v
	}
	for _, p := range params {
		if _, ok := result[p.Name]; ok {
			continue
		}
		if v, ok := saved[helper.ParamConfigKey(p.Name)]; ok && v != "" {
			result[p.Name] = v
		} else if v, ok := opts.Params[p.Name]; ok {
			result[p.Name] = v
		}
	}
	var missing *helper.ErrMissingParam
	if _, err := helper.ResolveParams(params, result); err != nil && !errors.As(err, &missing) {
		return nil, err
	}

	showResources := spec != nil

	// ── resolve resource display values ───────────────────────────────────────
	// Priority: CLI flags (opts.Resources) > saved config > script defaults (spec).
	cpus := 0
	memMB := int64(0)
	var walltime time.Duration
	if opts.Resources != nil {
		cpus = opts.Resources.CpusPerTask
		memMB = opts.Resources.GetMemPerNodeMB()
		walltime = opts.Resources.Time
	}
	// Saved config resource defaults.
	if cpus == 0 {
		if v, ok := saved["cpu"]; ok {
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				cpus = n
			}
		}
	}
	if memMB == 0 {
		if v, ok := saved["mem"]; ok {
			if mb, err := units.ParseSizeInput(v); err == nil && mb > 0 {
				memMB = mb
			}
		}
	}
	if walltime == 0 {
		if v, ok := saved["time"]; ok {
			if d, err := units.ParseTimeInput(v); err == nil && d > 0 {
				walltime = d
			}
		}
	}
	if spec != nil {
		if cpus == 0 && spec.CpusPerTask > 0 {
			cpus = spec.CpusPerTask
		}
		if memMB == 0 {
			if mb := spec.GetMemPerNodeMB(); mb > 0 {
				memMB = mb
			}
		}
		if walltime == 0 && spec.Time > 0 {
			walltime = spec.Time
		}
	}
	if opts.Resources == nil {
		opts.Resources = &scheduler.ResourceSpec{}
	}
	opts.Resources.CpusPerTask = cpus
	opts.Resources.MemPerNodeMB = memMB
	opts.Resources.Time = walltime
	cpuDisp := fmt.Sprintf("%d", cpus)
	if cpus == 0 {
		cpuDisp = "(none)"
	}
	memDisp := units.FormatSizeInput(memMB)
	if memMB == 0 {
		memDisp = "(none)"
	}
	timeDisp := units.FormatDuration(walltime)
	if walltime == 0 {
		timeDisp = "(none)"
	}
	gpuDisp := helper.FormatGpuSpec(opts.Resources)
	if gpuDisp == "" {
		if v, ok := saved["gpu"]; ok && v != "" && v != "(none)" {
			if gpu, err := scheduler.ParseGPU(v); err == nil {
				opts.Resources.Gpu = gpu
				gpuDisp = v
			}
		}
	}
	if gpuDisp == "" {
		gpuDisp = "(none)"
	}

	// ── resolve account/partition display values ──────────────────────────────
	// Priority: CLI flag (opts.Account/.Partition) > saved config >
	// scheduler default. No script-header tier — account/partition
	// describe the user's cluster access, not something a script author can know.
	account := opts.Account
	if account == "" {
		account = saved["account"]
	}
	if account == "" {
		account = scheduler.Account()
	}
	partition := opts.Partition
	if partition == "" {
		partition = saved["partition"]
	}
	if partition == "" {
		partition = scheduler.Partition()
	}
	opts.Account = account
	opts.Partition = partition
	accountDisp := account
	if accountDisp == "" {
		accountDisp = "(scheduler default)"
	}
	partitionDisp := partition
	if partitionDisp == "" {
		partitionDisp = "(scheduler default)"
	}

	// ── compute column width for path/env/overlay/param rows ─────────────────
	maxDK := 1
	for _, p := range params {
		maxDK = max(maxDK, len(p.Name))
	}

	printRow := func(key, val, desc, choices string) {
		valPad := strings.Repeat(" ", max(0, 20-len(val)))
		choicesStr := ""
		if choices != "" {
			choicesStr = "  " + utils.StyleDim(choices)
		}
		fmt.Printf("  %-*s: %s%s  %s%s\n", maxDK, key, val, valPad, utils.StyleDim(desc), choicesStr)
	}

	// ── print combined table ──────────────────────────────────────────────────
	utils.PrintMessage("Settings:")

	// Resources: c/m/t on one line, g on its own.
	if showResources {
		fmt.Printf("  c: %s  CPUs   m: %s  Memory   t: %s  Walltime   g: %s  GPU\n",
			cpuDisp, memDisp, timeDisp, gpuDisp)
	}
	fmt.Printf("  a: %s  Account   p: %s  Partition\n", accountDisp, partitionDisp)

	// Path and env img (always shown).
	effectiveCwd := opts.CWD
	if effectiveCwd == "" {
		effectiveCwd, _ = os.Getwd()
	}
	cwdDisp := opts.CWD
	if cwdDisp == "" {
		cwdDisp = effectiveCwd + " (cwd)"
	}
	envDisp := opts.EnvImg
	if envDisp == "" {
		envDisp = "(none)"
	} else if rel, err := filepath.Rel(effectiveCwd, envDisp); err == nil && !strings.HasPrefix(rel, "..") {
		envDisp = rel
	}
	printRow("w", cwdDisp, "Working directory", "")
	printRow("e", envDisp, "Writable overlay (.img)", "")

	// Read-only overlays (omitted when none).
	if len(opts.Overlays) > 0 {
		printRow("o", strings.Join(opts.Overlays, ", "), "Read-only overlays", "")
	}

	// Script params at the end, each shown with its value, else its default.
	for _, p := range params {
		val, ok := result[p.Name]
		switch {
		case !ok && p.Default != "":
			val = p.Default
		case val == "" && p.Optional:
			val = "(optional)"
		case val == "":
			val = "(required)"
		}
		printRow(p.Name, val, p.Desc, helper.FormatChoices(p.Values, 0, 0))
	}

	// ── edit loop ─────────────────────────────────────────────────────────────
	fmt.Print("[Enter to continue, or key value to update]: ")
	for {
		line, err := utils.ReadLineContext(ctx)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(line) == "" {
			break
		}
		k, v, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || strings.TrimSpace(v) == "" {
			fmt.Print("[?] Format: key value — try again: ")
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)

		// A parameter is named exactly as declared, and comes before the built-in keys.
		if i := slices.IndexFunc(params, func(p helperscript.Param) bool { return p.Name == k }); i >= 0 {
			p := params[i]
			if v == "-" && p.Optional {
				v = ""
			}
			if v != "" && len(p.Values) > 0 && !slices.Contains(p.Values, v) {
				fmt.Printf("[?] %q is not one of %s — try again: ", v, strings.Join(p.Values, ", "))
				continue
			}
			result[p.Name] = v
			fmt.Printf("  %s updated to %s\n", k, v)
			fmt.Print("[Enter to continue, or key value to update]: ")
			continue
		}
		k = strings.ToLower(k)

		// Resource keys.
		if showResources {
			if opts.Resources == nil {
				opts.Resources = &scheduler.ResourceSpec{}
			}
			handled := true
			var confirm string
			switch k {
			case "c", "cpu":
				n, err := strconv.Atoi(v)
				if err != nil || n <= 0 {
					fmt.Printf("[?] Invalid CPUs value %q — try again: ", v)
					continue
				}
				opts.Resources.CpusPerTask = n
				confirm = fmt.Sprintf("%d", n)
			case "m", "mem", "memory":
				mb, err := units.ParseSizeInput(v)
				if err != nil {
					fmt.Printf("[?] Invalid memory %q — try again: ", v)
					continue
				}
				opts.Resources.MemPerNodeMB = mb
				confirm = units.FormatSizeInput(mb)
			case "t", "time", "walltime":
				d, err := units.ParseTimeInput(v)
				if err != nil {
					fmt.Printf("[?] Invalid walltime %q — try again: ", v)
					continue
				}
				opts.Resources.Time = d
				confirm = units.FormatDuration(d)
			case "g", "gpu":
				gpu, err := scheduler.ParseGPU(v)
				if err != nil {
					fmt.Printf("[?] Invalid GPU %q — try again: ", v)
					continue
				}
				opts.Resources.Gpu = gpu
				confirm = v
			default:
				handled = false
			}
			if handled {
				fmt.Printf("  %s updated to %s\n", k, confirm)
				fmt.Print("[Enter to continue, or key value to update]: ")
				continue
			}
		}

		// Path / env / overlay keys.
		switch k {
		case "w":
			if v == "-" {
				opts.CWD = ""
				fmt.Println("  w cleared")
			} else {
				opts.CWD = v
				fmt.Printf("  w updated to %s\n", v)
			}
			fmt.Print("[Enter to continue, or key value to update]: ")
			continue
		case "e":
			if v == "-" {
				opts.EnvImg = ""
				fmt.Println("  e cleared")
			} else {
				opts.EnvImg = v
				fmt.Printf("  e updated to %s\n", v)
			}
			fmt.Print("[Enter to continue, or key value to update]: ")
			continue
		case "o":
			if v == "-" {
				opts.Overlays = nil
				fmt.Println("  o cleared")
			} else {
				opts.Overlays = strings.Fields(v)
				fmt.Printf("  o updated to %s\n", v)
			}
			fmt.Print("[Enter to continue, or key value to update]: ")
			continue
		case "a", "account":
			if v == "-" {
				opts.Account = ""
				fmt.Println("  a cleared")
			} else {
				opts.Account = v
				fmt.Printf("  a updated to %s\n", v)
			}
			fmt.Print("[Enter to continue, or key value to update]: ")
			continue
		case "p", "partition":
			if v == "-" {
				opts.Partition = ""
				fmt.Println("  p cleared")
			} else {
				opts.Partition = v
				fmt.Printf("  p updated to %s\n", v)
			}
			fmt.Print("[Enter to continue, or key value to update]: ")
			continue
		}

		var validKeys []string
		if showResources {
			validKeys = append(validKeys, "c", "m", "t", "g")
		}
		validKeys = append(validKeys, "w", "e", "o", "a", "p")
		for _, p := range params {
			validKeys = append(validKeys, p.Name)
		}
		fmt.Printf("[?] Unknown key %q (valid: %s) — try again: ", k, strings.Join(validKeys, ", "))
	}

	return result, nil
}

// PrintLaunchSpec prints the resolved launch settings before a helper starts.
func PrintLaunchSpec(plan *helper.RunPlan) {
	opts := plan.Options
	params := plan.Params
	spec := plan.Spec
	userOverlays := plan.UserOverlays

	utils.PrintMessage("Helper launch settings:")
	utils.PrintMessage("  Helper:   %s", opts.ScriptName)
	if opts.CWD != "" {
		utils.PrintMessage("  CWD:      %s", opts.CWD)
	}
	if spec != nil {
		if spec.CpusPerTask > 0 {
			utils.PrintMessage("  CPUs:     %d", spec.CpusPerTask)
		}
		if mb := spec.GetMemPerNodeMB(); mb > 0 {
			utils.PrintMessage("  Memory:   %s", units.FormatSizeInput(mb))
		}
		if spec.Time > 0 {
			utils.PrintMessage("  Walltime: %s", units.FormatDuration(spec.Time))
		}
	}
	if gpu := helper.FormatGpuSpec(plan.Spec); gpu != "" {
		utils.PrintMessage("  GPU:      %s", gpu)
	}
	if opts.Account != "" {
		utils.PrintMessage("  Account:  %s", opts.Account)
	}
	if opts.Partition != "" {
		utils.PrintMessage("  Partition: %s", opts.Partition)
	}
	if opts.NoProject {
		utils.PrintMessage("  Project:  ignored")
	}
	// A summary, so a base that is not installed yet is reported rather than
	// resolved: the launch that follows is what has to succeed or fail.
	base, err := config.GetBaseImage()
	if err != nil {
		base = "(" + err.Error() + ")"
	}
	utils.PrintMessage("  Base:     %s", base)
	if opts.EnvImg != "" {
		utils.PrintMessage("  Env:      %s", opts.EnvImg)
	}
	if len(userOverlays) > 0 {
		utils.PrintMessage("  Overlay:  %s", strings.Join(userOverlays, ", "))
	}
	for _, m := range plan.Slots {
		utils.PrintMessage("  Slot:     %s = %s (%s)", m.Binding.Name, m.Name, m.Binding.Source)
	}
	for _, o := range plan.Optional {
		state := "mounted"
		if o.Path == "" {
			state = "not installed, skipped"
		}
		utils.PrintMessage("  Optional: %s (%s)", o.Name, state)
	}
	for _, p := range plan.Header.Params {
		if v, ok := params[p.Name]; ok {
			utils.PrintMessage("  %s: %s", p.Name, v)
		}
	}
}

// WaitBeforeStart prints a countdown and blocks until done or ctx is cancelled.
func WaitBeforeStart(ctx context.Context, d time.Duration) error {
	utils.PrintMessage("Starting in %s. Press Ctrl-C to cancel.", d.Round(time.Second))
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// GuidedOverlayCreate runs the interactive wizard for creating a writable conda
// overlay and installing the helper's #ENV_PACKAGE: packages.
// cwd is the working directory used to compute the default overlay path (env.img
// lives next to the project so FindEnvOverlay can auto-detect it on later runs).
// Returns the path of the created image.
func GuidedOverlayCreate(ctx context.Context, helperName string, h helperscript.Header, cwd string) (string, error) {
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	defaultPath := filepath.Join(cwd, "env.img")

	utils.PrintMessage("%s requires a writable environment overlay.", helperName)
	utils.PrintMessage("No overlay specified with -e/--env-overlay.")

	imgPath, err := promptDefault(ctx, "[?] Overlay path", defaultPath)
	if err != nil {
		return "", err
	}
	sizeStr, err := promptDefault(ctx, "[?] Overlay size", ext3.DefaultSize)
	if err != nil {
		return "", err
	}
	sizeMB64, err := units.ParseSizeInput(sizeStr)
	if err == nil && sizeMB64 == 0 {
		err = fmt.Errorf("a size is required")
	}
	if err != nil {
		return "", err
	}
	sizeMB := int(sizeMB64)
	allPkgs, err := promptPackageSpecs(ctx, h.Packages)
	if err != nil {
		return "", err
	}

	extraPkgs, err := promptDefault(ctx, "[?] Extra packages (space-separated, or Enter to skip)", "")
	if err != nil {
		return "", err
	}
	if extraPkgs != "" {
		allPkgs = append(allPkgs, strings.Fields(extraPkgs)...)
	}

	if err := utils.MkdirAllShared(filepath.Dir(imgPath)); err != nil {
		return "", fmt.Errorf("creating overlay directory: %w", err)
	}

	opts := &ext3.CreateOptions{
		Path:    imgPath,
		SizeMB:  sizeMB,
		Profile: ext3.ProfileSmall,
	}
	io := cntexec.IO{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}
	if len(allPkgs) > 0 {
		utils.PrintMessage("Creating overlay and installing packages: %s", cntexec.DescribeInitialCondaPackages(allPkgs))
	} else {
		utils.PrintMessage("Creating overlay; conda initialization will happen on first install")
	}
	pin := helper.PinCommand(h.Packages)
	if len(allPkgs) > 0 || pin != "" {
		if _, err := build.ResolveBase(ctx); err != nil {
			return "", fmt.Errorf("overlay creation failed: %w", err)
		}
	}
	if err := cntexec.CreateCondaOverlay(ctx, opts, allPkgs, pin, false, io); err != nil {
		return "", fmt.Errorf("overlay creation failed: %w", err)
	}
	utils.PrintSuccess("Created overlay %s", imgPath)

	return imgPath, nil
}

// promptPackageSpecs is the spec that installs each package, in the order written.
//   - A package with prompt= asks its version, from the versions conda lists within its range. An empty answer takes the newest.
//   - One with a range and no prompt= takes the newest in range, so micromamba never gets a range.
//   - Any other is installed as written.
func promptPackageSpecs(ctx context.Context, pkgs []helperscript.Package) ([]string, error) {
	var specs []string
	for _, p := range pkgs {
		if !helper.NeedsVersion(p) {
			specs = append(specs, helper.InstallSpec(p, ""))
			continue
		}
		versions, err := helper.PackageVersions(p)
		if err != nil {
			return nil, err
		}
		version := versions[0]
		if p.Prompt != "" {
			utils.PrintMessage("Available %s: %s", p.Name, strings.Join(versionChoicesDisplay(versions), ", "))
			if version, err = promptDefault(ctx, "[?] "+p.Prompt, versions[0]); err != nil {
				return nil, err
			}
		}
		specs = append(specs, helper.InstallSpec(p, version))
	}
	return specs, nil
}

// GuidedInstallMissing offers to install the #ENV_PACKAGE: packages a check found missing or outside their range, asking each prompt= version first, and installs them into the overlay when confirmed.
func GuidedInstallMissing(ctx context.Context, e *helper.ErrMissingPackages) error {
	utils.PrintWarning("Conda packages not satisfied in %s:", e.EnvImg)
	for _, m := range e.Messages {
		fmt.Printf("  %s\n", m)
	}
	specs, err := promptPackageSpecs(ctx, e.Packages)
	if err != nil {
		return err
	}

	fmt.Print("[?] Install missing packages? [Y/n]: ")
	line, err := utils.ReadLineContext(ctx)
	if err != nil {
		return err
	}
	if line != "" && strings.ToLower(strings.TrimSpace(line)) != "y" {
		return fmt.Errorf("aborted — install missing packages manually, then retry")
	}
	utils.PrintMessage("Installing: %s", strings.Join(specs, " "))
	return cntexec.InstallPackages(ctx, e.EnvImg, specs, false, cntexec.IO{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr})
}

// MonitorHelper polls NFS state files until the service is ready or the job finishes.
//   - Attached, Ctrl+C detaches and leaves the job running.
//   - Detached, it is a background watcher printing into the launching terminal: it has no Ctrl+C handling and also ends when the helper is stopped before it is ready.
func MonitorHelper(ctx context.Context, id string, detached bool) error {
	var sig chan os.Signal
	if !detached {
		sig = make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
		defer signal.Stop(sig)
		utils.PrintMessage("Waiting for service to start...")
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	var msgOffset int64
	ticks := 0

	for {
		select {
		case <-sig:
			utils.PrintMessage("Detached; the helper is still running. Stop it with `condatainer helper stop`, or check it with `condatainer helper`.")
			return nil

		case <-ctx.Done():
			return nil

		case <-ticker.C:
			ticks++
			r := helper.PollOnce(id, msgOffset)
			msgOffset = r.NewOffset

			if r.Start != nil {
				_ = helper.UpdateHistoryRun(id, func(run *helper.HelperRun) { run.ApplyStart(r.Start) })
			}

			// A detached watcher prints into a terminal the shell may be waiting on.
			if detached && (len(r.NewMessages) > 0 || r.Ready != nil || r.Done != nil) {
				fmt.Print("\r\n")
			}
			for _, m := range r.NewMessages {
				switch m.Level {
				case "warn":
					utils.PrintWarning("%s", m.Text)
				case "error":
					utils.PrintError("%s", m.Text)
				default:
					utils.PrintMessage("%s", m.Text)
				}
			}

			if r.Ready != nil {
				rs := r.Ready
				tmp := &helper.HelperRun{ID: id, Port: rs.Port, URLPath: rs.URLPath, ExternalURL: rs.ExternalURL}
				// The link follows the mode the run was submitted with.
				_ = helper.UpdateHistoryRun(id, func(run *helper.HelperRun) {
					run.ApplyReady(rs)
					tmp.URLMode = run.URLMode
				})
				if u := tmp.AccessURL(config.GetRunningServerPort()); u != "" {
					if detached {
						utils.PrintSuccess("%s is ready. Access at:", id)
						utils.PrintLink(server.TokenLink(u))
					} else {
						utils.PrintSuccess("Access at:")
						utils.PrintLink(server.TokenLink(u))
					}
				}
				if n := helper.Notification(); n == "terminal" || n == "both" {
					fmt.Print("\a")
					time.Sleep(1100 * time.Millisecond)
					fmt.Print("\a")
				}
				return nil
			}

			if r.Done != nil {
				status := "failed"
				if r.Done.ExitCode == 0 || r.Done.ExitCode >= 128 { // 128+ is a signal: a stop
					status = "done"
				} else {
					utils.PrintError("Helper %s failed (exit %d). Log: %s",
						id, r.Done.ExitCode, helper.JobLogFilePath(id))
				}
				_ = helper.UpdateHistoryStatus(id, status, r.Done.Ts)
				if status == "failed" {
					return fmt.Errorf("helper %s exited with non-zero code", id)
				}
				utils.PrintMessage("Helper %s finished.", id)
				return nil
			}

			// Stopped or closed out elsewhere before it was ever ready.
			if detached && ticks%5 == 0 && helperInactive(id) {
				return nil
			}
		}
	}
}

// helperInactive reports that the helper's history entry is gone or finished.
func helperInactive(id string) bool {
	run := helper.HistoryEntryForID(id)
	return run == nil || run.Status == "done" || run.Status == "failed"
}

// FormatAge formats an elapsed duration as a compact human-readable string
// (e.g. "6h11m", "2d3h", "45m", "<1m") suitable for "... %s ago" displays.
func FormatAge(d time.Duration) string {
	d = d.Round(time.Minute)
	if d < time.Minute {
		return "<1m"
	}
	days := int(d.Hours()) / 24
	hours := int(d.Hours()) % 24
	mins := int(d.Minutes()) % 60
	switch {
	case days > 0 && hours > 0:
		return fmt.Sprintf("%dd%dh", days, hours)
	case days > 0:
		return fmt.Sprintf("%dd", days)
	case hours > 0 && mins > 0:
		return fmt.Sprintf("%dh%dm", hours, mins)
	case hours > 0:
		return fmt.Sprintf("%dh", hours)
	default:
		return fmt.Sprintf("%dm", mins)
	}
}

// RunStatusTag returns the bracketed status tag and verb for an active run,
// e.g. ("[PENDING]", "submitted") or ("[RUNNING]", "started").
func RunStatusTag(r *helper.HelperRun) (tag, verb string) {
	switch r.Status {
	case "pending":
		return "[PENDING]", "submitted"
	case "starting":
		return "[STARTING]", "started"
	default:
		return "[RUNNING]", "started"
	}
}

// formatRunSlots lists the overlay each slot mounted, as `name=overlay`, in name order.
func formatRunSlots(r *helper.HelperRun) string {
	names := make([]string, 0, len(r.Slots))
	for name := range r.Slots {
		names = append(names, name)
	}
	sort.Strings(names)
	for i, name := range names {
		names[i] = name + "=" + r.Slots[name]
	}
	return strings.Join(names, " ")
}

// FormatRunResources returns a compact resource summary like "4c/16GB/12h/a100:1".
func FormatRunResources(r *helper.HelperRun) string { return formatRunResources(r) }

func formatRunResources(r *helper.HelperRun) string {
	var parts []string
	if r.CPU > 0 {
		parts = append(parts, fmt.Sprintf("%dc", r.CPU))
	}
	if r.Mem != "" {
		parts = append(parts, r.Mem)
	}
	if r.WalltimeSecs > 0 {
		parts = append(parts, units.FormatDuration(r.Walltime()))
	}
	if r.GPU != "" {
		parts = append(parts, r.GPU)
	}
	return strings.Join(parts, "/")
}

func promptDefault(ctx context.Context, prompt, defaultVal string) (string, error) {
	if defaultVal != "" {
		fmt.Printf("%s [%s]: ", prompt, defaultVal)
	} else {
		fmt.Printf("%s: ", prompt)
	}
	line, err := utils.ReadLineContext(ctx)
	if err != nil {
		return "", err
	}
	if line == "" {
		return defaultVal, nil
	}
	return line, nil
}

// OfferStopPicker prompts the user to choose which running instance(s) to stop.
//   - When name is empty, lists all running helpers with their names shown.
//   - Returns the runs to stop: one entry when the user picks a number, all when "a" is entered.
//   - Returns nil slice (no error) when the user cancels with an invalid input.
func OfferStopPicker(ctx context.Context, name string, running []*helper.HelperRun) ([]*helper.HelperRun, error) {
	if name == "" {
		fmt.Println("Running helpers:")
	} else {
		fmt.Printf("Multiple %s instances running:\n", name)
	}
	for i, r := range running {
		age := FormatAge(time.Since(r.StartedAt))
		cwd := r.CWD
		if cwd == "" {
			cwd = "(no cwd)"
		}
		res := formatRunResources(r)
		tag, verb := RunStatusTag(r)
		if name == "" {
			fmt.Printf("  %d. %-20s  %-36s  %-14s  %s %s %s ago\n", i+1, utils.StyleName(r.Name), cwd, res, tag, verb, age)
		} else {
			fmt.Printf("  %d. %-36s  %-14s  %s %s %s ago\n", i+1, cwd, res, tag, verb, age)
		}
	}
	fmt.Print("  a. Stop all\n  n. None\n\n[?] Which to stop [")
	for i := range running {
		fmt.Printf("%d/", i+1)
	}
	fmt.Print("a/n]: ")

	line, err := utils.ReadLineContext(ctx)
	if err != nil {
		return nil, err
	}
	line = strings.TrimSpace(line)
	if line == "n" || line == "" {
		return nil, nil // cancelled
	}
	if line == "a" {
		return running, nil
	}
	idx, convErr := strconv.Atoi(line)
	if convErr != nil || idx < 1 || idx > len(running) {
		return nil, nil // cancelled
	}
	return []*helper.HelperRun{running[idx-1]}, nil
}
