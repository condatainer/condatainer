package helper

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/condatainer/condatainer/internal/runtime/mount"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
)

// ApplyParamFlags scans raw CLI args for flags defined by params.
//   - Standard resource flags (-c/-m/-t/-g/-b/-e/-o/-w) are already parsed by cobra and must NOT be in args — this handles only helper-specific #PARAM: flags.
//   - Returns (values map, unrecognised args, error).
func ApplyParamFlags(params []HelperParam, args []string) (map[string]string, []string, error) {
	values := make(map[string]string)
	var extra []string

	// Build lookup maps: long flag → param, short flag → param
	byLong := make(map[string]*HelperParam, len(params))
	byShort := make(map[string]*HelperParam, len(params))
	for i := range params {
		p := &params[i]
		if p.LongFlag != "" {
			byLong[p.LongFlag] = p
		}
		if p.ShortFlag != "" {
			byShort[p.ShortFlag] = p
		}
	}

	i := 0
	for i < len(args) {
		arg := args[i]
		if p := byLong[arg]; p != nil {
			i++
			if i >= len(args) {
				return nil, nil, fmt.Errorf("flag %s requires a value", arg)
			}
			values[p.Key] = args[i]
			i++
			continue
		}
		if p := byShort[arg]; p != nil {
			i++
			if i >= len(args) {
				return nil, nil, fmt.Errorf("flag %s requires a value", arg)
			}
			values[p.Key] = args[i]
			i++
			continue
		}
		// Handle --flag=value form
		if strings.HasPrefix(arg, "--") {
			flagName, val, hasVal := strings.Cut(arg, "=")
			if p := byLong[flagName]; p != nil {
				if !hasVal {
					return nil, nil, fmt.Errorf("flag %s requires a value", flagName)
				}
				values[p.Key] = val
				i++
				continue
			}
		}
		extra = append(extra, arg)
		i++
	}
	return values, extra, nil
}

// ReservedShortFlags is the set of short flags consumed by parsePostScriptHelperFlags.
// -l/-u are cobra-level only and never reach script arg parsing, so they are excluded.
var ReservedShortFlags = map[string]string{
	"-c": "--cpu", "-m": "--mem", "-t": "--time", "-g": "--gpu",
	"-e": "--env-img", "-o": "--overlay", "-w": "--cwd",
	"-A": "--account", "-p": "--partition",
}

// ValidateHelperParamConflicts returns an error if any #PARAM: short flag clashes
// with a short flag reserved by condatainer's script-level flag parser.
func ValidateHelperParamConflicts(params []HelperParam) error {
	for _, p := range params {
		if p.ShortFlag != "" {
			if builtin, conflict := ReservedShortFlags[p.ShortFlag]; conflict {
				return fmt.Errorf(
					"helper param %q uses short flag %s which conflicts with built-in %s\n"+
						"  Fix: change the short flag in the #PARAM: header to a different letter",
					p.Key, p.ShortFlag, builtin)
			}
		}
	}
	return nil
}

// RunFlagRoutes says, for every flag `helper run` accepts, where it takes effect.
//   - RouteExec: buildCondatainerCmd writes it into the `condatainer exec` line the job runs.
//   - RouteJob: it sets the job's resources or scheduler options, not the exec line.
//   - RouteLauncher: only the launching command acts on it.
//   - A new flag must be listed here, and TestEveryRunFlagHasARoute fails until it is.
var RunFlagRoutes = map[string]string{
	"overlay": RouteExec, "env-img": RouteExec, "cwd": RouteExec, "no-project": RouteExec, "gpu": RouteExec, "slot": RouteExec,
	"cpu": RouteJob, "mem": RouteJob, "time": RouteJob, "account": RouteJob, "partition": RouteJob, "exclude-nodes": RouteJob,
	"new": RouteLauncher, "wait": RouteLauncher,
}

// The places a `helper run` flag can take effect, as RunFlagRoutes values.
const (
	RouteExec     = "exec"
	RouteJob      = "job"
	RouteLauncher = "launcher"
)

// PrintRunFlags prints the flags `helper run` accepts after the helper name, in one list for every help screen.
//   - spec fills in the defaults of a helper. Nil prints the flags without them.
func PrintRunFlags(w io.Writer, spec *scheduler.ResourceSpec) {
	def := func(value string) string {
		if spec == nil {
			return ""
		}
		return fmt.Sprintf("   (default: %s)", value)
	}
	cpus, mem, timeStr := "0", "", ""
	if spec != nil {
		cpus = fmt.Sprint(spec.CpusPerTask)
		if mb := spec.GetMemPerNodeMB(); mb > 0 {
			mem = units.FormatSizeInput(mb)
		}
		if spec.Time > 0 {
			timeStr = units.FormatDuration(spec.Time)
		}
	}
	fmt.Fprintln(w, "Run Flags:")
	fmt.Fprintf(w, "  -c, --cpu         CPUs per job%s\n", def(cpus))
	fmt.Fprintf(w, "  -m, --mem         Memory; a bare number is GiB%s\n", def(mem))
	fmt.Fprintf(w, "  -t, --time        Walltime; a bare number is hours%s\n", def(timeStr))
	fmt.Fprintln(w, "  -g, --gpu         GPU spec (e.g. a100:1)")
	fmt.Fprintln(w, "  -e, --env-img     Writable overlay (.img)")
	fmt.Fprintln(w, "  -o, --overlay     Additional read-only overlay (repeatable)")
	fmt.Fprintln(w, "      --slot <s=o>  Bind a #SLOT: to an overlay, once per slot")
	fmt.Fprintln(w, "  -w, --cwd <path>  Change working directory (e.g. -w .)")
	fmt.Fprintln(w, "  -A, --account     Billing/allocation account")
	fmt.Fprintln(w, "  -p, --partition   Partition/queue")
	fmt.Fprintln(w, "      --exclude-nodes <a,b>  Nodes the job must not run on (empty for none)")
	fmt.Fprintln(w, "      --new         Skip reuse prompt, force new instance")
	fmt.Fprintln(w, "      --no-project  Ignore the project: its lock, root and distro")
	fmt.Fprintln(w, "      --wait        Stay attached until the app is ready")
}

// PrintHelperUsage prints the combined --help text for a helper.
// versions is the map from ParseHelperScriptMeta().ParamValues; pass nil if unavailable.
func PrintHelperUsage(scriptName string, params []HelperParam, slots []mount.Decl, spec *scheduler.ResourceSpec, versions map[string][]string) {
	fmt.Printf("Usage: condatainer helper run %s [flags]\n\n", scriptName)
	if spec == nil {
		spec = &scheduler.ResourceSpec{}
	}
	PrintRunFlags(os.Stdout, spec)
	if len(params) > 0 {
		fmt.Println("\nHelper Flags:")
		for _, p := range params {
			flags := ""
			if p.ShortFlag != "" && p.LongFlag != "" {
				flags = fmt.Sprintf("%s, %s", p.ShortFlag, p.LongFlag)
			} else if p.LongFlag != "" {
				flags = "    " + p.LongFlag // align --long under the --long part of "-x, --long"
			} else if p.ShortFlag != "" {
				flags = p.ShortFlag
			}
			defStr := ""
			if p.Default != "" {
				defStr = fmt.Sprintf(" (default: %s)", p.Default)
			}
			choicesStr := ""
			if versions != nil {
				if vlist := versions[p.Key]; len(vlist) > 0 {
					choicesStr = "  " + utils.StyleDim(FormatChoicesInline(vlist))
				}
			}
			if flags != "" {
				fmt.Printf("  %-18s%s%s%s\n", flags, p.Description, defStr, choicesStr)
			} else {
				fmt.Printf("  %-18s%s%s%s  [prompt-only]\n", p.Key, p.Description, defStr, choicesStr)
			}
		}
	}
	printSlots(os.Stdout, slots)
	fmt.Printf("\nSaved defaults: condatainer helper config %s [list | set KEY VALUE]\n", scriptName)
}

// printSlots lists each slot with its default, its choices and what its overlay must provide.
func printSlots(w io.Writer, slots []mount.Decl) {
	if len(slots) == 0 {
		return
	}
	fmt.Fprintln(w, "\nSlots (--slot NAME=OVERLAY):")
	for _, d := range slots {
		switch {
		case d.Default != "":
			fmt.Fprintf(w, "  %-12s default: %s\n", d.Name, d.Default)
		case d.Optional:
			fmt.Fprintf(w, "  %-12s optional\n", d.Name)
		default:
			fmt.Fprintf(w, "  %-12s required\n", d.Name)
		}
		if len(d.Choices) > 0 {
			label := "choices"
			if d.Open {
				label = "suggested"
			}
			fmt.Fprintf(w, "  %-12s %s: %s\n", "", label, strings.Join(d.ChoiceLabels(), ", "))
		}
		var needs []string
		for _, v := range d.Env {
			needs = append(needs, "$"+v)
		}
		for _, c := range d.Bin {
			needs = append(needs, c+" on PATH")
		}
		if len(needs) > 0 {
			fmt.Fprintf(w, "  %-12s needs: %s\n", "", strings.Join(needs, ", "))
		}
	}
}

// FormatChoicesInline formats a value list for single-line display.
//   - Version lists (entries containing a dot) are grouped by minor version with the patch shown in dim parentheses: "3.13(.2), 3.12(.10), 3.11(.12)".
//   - Option lists are joined with " | ": "github | microsoft".
func FormatChoicesInline(vlist []string) string {
	if len(vlist) == 0 {
		return ""
	}
	// Detect version list: first entry must have at least one dot.
	if !strings.Contains(vlist[0], ".") {
		return strings.Join(vlist, " | ")
	}
	seen := map[string]bool{}
	var parts []string
	for _, v := range vlist {
		segs := strings.SplitN(v, ".", 3)
		if len(segs) < 2 {
			continue
		}
		minor := segs[0] + "." + segs[1]
		if seen[minor] {
			continue
		}
		seen[minor] = true
		entry := minor
		if len(segs) == 3 {
			entry += "(." + segs[2] + ")"
		}
		parts = append(parts, entry)
	}
	return strings.Join(parts, ", ")
}
