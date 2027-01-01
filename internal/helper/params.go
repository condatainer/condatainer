package helper

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/runtime/mount"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
)

// ErrParam is returned for a parameter value a helper does not take.
var ErrParam = errors.New("invalid parameter")

// ParseParamValues reads --param values, each written NAME=VALUE, into a map.
//   - A value may be empty, as NAME=, which an optional parameter takes.
//   - A name given twice is refused.
func ParseParamValues(values []string) (map[string]string, error) {
	out := make(map[string]string, len(values))
	for _, v := range values {
		name, value, ok := strings.Cut(v, "=")
		switch {
		case !ok || name == "":
			return nil, fmt.Errorf("%w: --param %s is not NAME=VALUE", ErrParam, v)
		case hasKey(out, name):
			return nil, fmt.Errorf("%w: --param %s is given twice", ErrParam, name)
		}
		out[name] = value
	}
	return out, nil
}

func hasKey(m map[string]string, k string) bool {
	_, ok := m[k]
	return ok
}

// ResolveParams decides each parameter's value from what was given, and returns every parameter's value.
//   - A name the helper does not declare is refused, and so is a value outside values=.
//   - An empty value is refused for a required parameter, and taken by an optional one.
//   - A parameter not given takes default=, or empty when optional. A required one not given is returned in *ErrMissingParam, with every other refusal reported first. The values resolved so far come back beside it.
func ResolveParams(declared []helperscript.Param, given map[string]string) (map[string]string, error) {
	var problems []string
	for name := range given {
		if !slices.ContainsFunc(declared, func(p helperscript.Param) bool { return p.Name == name }) {
			problems = append(problems, fmt.Sprintf("%s is not a parameter of this helper", name))
		}
	}
	out := make(map[string]string, len(declared))
	var missing []helperscript.Param
	for _, p := range declared {
		v, ok := given[p.Name]
		switch {
		case !ok && p.Default != "":
			out[p.Name] = p.Default
		case !ok && p.Optional:
			out[p.Name] = ""
		case !ok:
			missing = append(missing, p)
		case v == "" && !p.Optional:
			problems = append(problems, fmt.Sprintf("%s is required and cannot be empty", p.Name))
		case v != "" && len(p.Values) > 0 && !slices.Contains(p.Values, v):
			problems = append(problems, fmt.Sprintf("%s=%s is not one of %s", p.Name, v, strings.Join(p.Values, ", ")))
		default:
			out[p.Name] = v
		}
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return nil, fmt.Errorf("%w: %s", ErrParam, strings.Join(problems, "; "))
	}
	if len(missing) > 0 {
		return out, &ErrMissingParam{Params: missing}
	}
	return out, nil
}

// givenParams is what a run records of its parameters: the values given, leaving out one equal to its default, so a changed default= reaches a rerun.
func givenParams(declared []helperscript.Param, given map[string]string) map[string]string {
	out := map[string]string{}
	for _, p := range declared {
		if v, ok := given[p.Name]; ok && (v != p.Default || p.Default == "") {
			out[p.Name] = v
		}
	}
	return out
}

// exportedParams keys each parameter's value by the variable the script reads it as.
func exportedParams(declared []helperscript.Param, values map[string]string) map[string]string {
	out := make(map[string]string, len(values))
	for _, p := range declared {
		if v, ok := values[p.Name]; ok {
			out[p.Variable()] = v
		}
	}
	return out
}

// RunFlagRoutes says, for every flag `helper run` accepts, where it takes effect.
//   - RouteExec: buildCondatainerCmd writes it into the `condatainer exec` line the job runs.
//   - RouteJob: it sets the job's resources or scheduler options, not the exec line.
//   - RouteLauncher: only the launching command acts on it.
//   - A new flag must be listed here, and TestEveryRunFlagHasARoute fails until it is.
var RunFlagRoutes = map[string]string{
	"overlay": RouteExec, "env-overlay": RouteExec, "cwd": RouteExec, "no-project": RouteExec, "gpu": RouteExec, "slot": RouteExec, "param": RouteExec,
	"cpu": RouteJob, "mem": RouteJob, "time": RouteJob, "account": RouteJob, "partition": RouteJob, "exclude-nodes": RouteJob,
	"rerun": RouteLauncher, "yes": RouteLauncher, "wait": RouteLauncher, "no-submit": RouteLauncher,
}

// The places a `helper run` flag can take effect, as RunFlagRoutes values.
const (
	RouteExec     = "exec"
	RouteJob      = "job"
	RouteLauncher = "launcher"
)

// PrintRunFlags prints the flags `helper run` accepts after the helper name, in one list for every help screen.
//   - The descriptions start in one column, three spaces after the longest flag, as pflag prints them.
//   - spec fills in the defaults of a helper. Nil prints the flags without them.
func PrintRunFlags(w io.Writer, spec *model.ResourceSpec) {
	var cpus, mem, walltime string
	if spec != nil {
		if spec.CpusPerRank > 0 {
			cpus = fmt.Sprint(spec.CpusPerRank)
		}
		if mb := spec.GetMemPerNodeMB(); mb > 0 {
			mem = units.FormatSizeInput(mb)
		}
		if spec.Time > 0 {
			walltime = units.FormatDuration(spec.Time)
		}
	}
	flags := []struct{ spec, text, def string }{
		{"-c, --cpu <n>", "CPUs per job", cpus},
		{"-m, --mem <size>", "Memory; a bare number is GiB", mem},
		{"-t, --time <time>", "Walltime; a bare number is hours", walltime},
		{"-g, --gpu <gpu>", "GPUs: a count, a type or both (1, a100, a100:2)", ""},
		{"-e, --env-overlay <img>", "Writable environment overlay (.img), or - for none", ""},
		{"-o, --overlay <name>", "Additional read-only overlay (repeatable)", ""},
		{"    --slot <name=overlay>", "Overlay for a slot, once per slot", ""},
		{"    --param <name=value>", "Value of a parameter, once per parameter", ""},
		{"-w, --cwd <path>", "Working directory of the helper", ""},
		{"-A, --account <name>", "Billing/allocation account", ""},
		{"-p, --partition <name>", "Partition/queue", ""},
		{"    --exclude-nodes <a,b>", "Nodes the job must not run on (empty for none)", ""},
		{"    --rerun <n|id>", "Use the settings of a past run, by number or id", ""},
		{"    --no-project", "Ignore the project: its lock, root and distro", ""},
		{"    --no-submit", "Disable job submission (run locally)", ""},
		{"    --wait", "Stay attached until the app is ready", ""},
		{"-y, --yes", "Start without asking", ""},
	}
	longest := 0
	for _, f := range flags {
		longest = max(longest, len(f.spec))
	}
	fmt.Fprintln(w, "Run Flags (after the name):")
	for _, f := range flags {
		if f.def != "" {
			f.text += " (default: " + f.def + ")"
		}
		fmt.Fprintf(w, "  %-*s   %s\n", longest, f.spec, f.text)
	}
}

// PrintHelperUsage prints a helper's --help: the run flags, then its slots and its parameters.
//   - width is the terminal's, or 0 when output is not a terminal. A list of choices is never cut.
func PrintHelperUsage(w io.Writer, scriptName string, h helperscript.Header, spec *model.ResourceSpec, width int) {
	fmt.Fprintf(w, "Usage: condatainer helper run %s [flags]\n\n", scriptName)
	if spec == nil {
		spec = &model.ResourceSpec{}
	}
	PrintRunFlags(w, spec)
	printSlots(w, h.Slots, width)
	printParams(w, h.Params, width)
	printPackages(w, h)
	printEnvVars(w, h)
	fmt.Fprintf(w, "\nSaved defaults: condatainer helper config %s [list | set KEY VALUE]\n", scriptName)
}

// printSlots lists each slot with its default, its choices and what its overlay must provide.
//   - A slot listed from a distro= line says which distro, after its desc=.
func printSlots(w io.Writer, slots []mount.Decl, width int) {
	if len(slots) == 0 {
		return
	}
	fmt.Fprintln(w, "\nSlots (--slot NAME=OVERLAY):")
	for _, d := range slots {
		desc := d.Desc
		if d.Distro != "" && !d.Missing {
			desc = strings.TrimSpace(desc + " (for " + d.Distro + ")")
		}
		fmt.Fprintln(w, strings.TrimRight(fmt.Sprintf("  %-12s %s", d.Name, desc), " "))
		switch {
		case d.Missing && d.Optional:
			fmt.Fprintf(w, "  %-12s no line for %s, left empty\n", "", d.Distro)
		case d.Missing:
			fmt.Fprintf(w, "  %-12s no line for %s, so it cannot start\n", "", d.Distro)
		case d.Default != "":
			fmt.Fprintf(w, "  %-12s default: %s\n", "", d.Short(d.Default))
		case d.Optional:
			fmt.Fprintf(w, "  %-12s optional\n", "")
		default:
			fmt.Fprintf(w, "  %-12s required\n", "")
		}
		if d.Ranged() {
			fmt.Fprintf(w, "  %-12s range: %s\n", "", d.Range())
		}
		if len(d.Choices) > 0 {
			label := "choices: "
			if d.Open {
				label = "suggested: "
			}
			fmt.Fprintf(w, "  %-12s %s%s\n", "", label, FormatChoices(d.ChoiceLabels(), width-15-len(label), 15+len(label)))
		}
		var needs []string
		for _, v := range d.Env {
			needs = append(needs, "$"+v)
		}
		for _, c := range d.Bin {
			if !strings.HasPrefix(c, "/") {
				c += " on PATH"
			}
			needs = append(needs, c)
		}
		if len(needs) > 0 {
			fmt.Fprintf(w, "  %-12s needs: %s\n", "", strings.Join(needs, ", "))
		}
	}
}

// printParams lists each parameter with its description, its default or whether it is required, and its values.
func printParams(w io.Writer, params []helperscript.Param, width int) {
	if len(params) == 0 {
		return
	}
	fmt.Fprintln(w, "\nParameters (--param NAME=VALUE):")
	for _, p := range params {
		fmt.Fprintf(w, "  %-12s %s\n", p.Name, p.Desc)
		switch {
		case p.Default != "":
			fmt.Fprintf(w, "  %-12s default: %s\n", "", p.Default)
		case p.Optional:
			fmt.Fprintf(w, "  %-12s optional\n", "")
		default:
			fmt.Fprintf(w, "  %-12s required\n", "")
		}
		if len(p.Values) > 0 {
			fmt.Fprintf(w, "  %-12s values: %s\n", "", FormatChoices(p.Values, width-23, 23))
		}
	}
}

// printPackages lists each #ENV_PACKAGE: with its range and whether a pin is recommended, or says that a writable overlay is needed when the helper lists none.
func printPackages(w io.Writer, h helperscript.Header) {
	if !h.EnvRequired {
		return
	}
	if len(h.Packages) == 0 {
		fmt.Fprintln(w, "\nNeeds a writable environment overlay (--env-overlay PATH).")
		return
	}
	fmt.Fprintln(w, "\nEnvironment overlay packages (--env-overlay PATH):")
	for _, p := range h.Packages {
		var notes []string
		if r := PackageRange(p); r != "" {
			notes = append(notes, r)
		}
		if p.Pin {
			notes = append(notes, "pin recommended")
		}
		fmt.Fprintln(w, strings.TrimRight(fmt.Sprintf("  %-12s %s", p.Spec, strings.Join(notes, "  ")), " "))
	}
}

// printEnvVars lists each #ENV_VAR: as the line of a .env file.
func printEnvVars(w io.Writer, h helperscript.Header) {
	if len(h.EnvVars) == 0 {
		return
	}
	fmt.Fprintln(w, "\nVariables for the environment overlay, in its .env file:")
	for _, v := range h.EnvVars {
		fmt.Fprintln(w, "  "+notation.FormatAssignment(v.Key, v.Value, v.Note))
	}
}

// FormatChoices joins a list of choices with ", ", in width columns.
//   - A list that fits one line, or any list when width is 0 or less, is shown whole on one line.
//   - A longer one is grouped by version: each name and minor version once, with its first patch in the list dimmed, as r/4.5(.1). An entry with no minor version is kept as written.
//   - What still does not fit is wrapped after a comma, and each further line starts with indent spaces.
//   - Nothing is cut, since nothing else would show the rest.
func FormatChoices(choices []string, width, indent int) string {
	whole := strings.Join(choices, ", ")
	if width <= 0 || len(whole) <= width {
		return whole
	}
	seen := map[string]bool{}
	var shown, styled []string // shown is what the terminal shows, to measure; styled is what is written
	for _, c := range choices {
		group, patch := splitPatch(c)
		if seen[group] {
			continue
		}
		seen[group] = true
		if patch == "" {
			shown, styled = append(shown, group), append(styled, group)
		} else {
			shown = append(shown, group+"("+patch+")")
			styled = append(styled, group+utils.StyleDim("("+patch+")"))
		}
	}
	var sb strings.Builder
	col := 0
	for i := range shown {
		n := len(shown[i])
		if i < len(shown)-1 {
			n++ // its comma
		}
		switch {
		case col > 0 && col+1+n > width:
			sb.WriteString("\n")
			sb.WriteString(strings.Repeat(" ", indent))
			col = 0
		case col > 0:
			sb.WriteString(" ")
			col++
		}
		sb.WriteString(styled[i])
		if i < len(shown)-1 {
			sb.WriteString(",")
		}
		col += n
	}
	return sb.String()
}

// splitPatch splits a choice at the dot before its patch: "r/4.5.1" is "r/4.5" and ".1". One with fewer than three version parts is returned whole.
func splitPatch(choice string) (group, patch string) {
	slash := strings.LastIndex(choice, "/")
	version := choice[slash+1:]
	parts := strings.SplitN(version, ".", 3)
	if len(parts) < 3 {
		return choice, ""
	}
	return choice[:slash+1] + parts[0] + "." + parts[1], "." + parts[2]
}
