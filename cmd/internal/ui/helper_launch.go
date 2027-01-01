package ui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/condatainer/condatainer/internal/helper"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/server"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
)

// launchRow is one line of the launch table: a label, its value, and the choices a missing value takes.
type launchRow struct {
	label, value string
	choices      []string
}

// PrintLaunchSpec prints the settings a helper starts with, one row each, and the problem a row has.
//   - problem is the error PlanRun returned, or nil. A missing parameter or slot shows `missing` and its choices, and an env overlay shows what is wrong with it.
//   - saved holds the saved-config keys that filled a value, which are marked (saved).
//   - width is the terminal width, or 0. Choices wrap to it, and are never cut.
func PrintLaunchSpec(w io.Writer, plan *helper.RunPlan, problem error, saved []string, width int) {
	opts := plan.Options
	isSaved := func(key string) string {
		for _, k := range saved {
			if k == key {
				return " (saved)"
			}
		}
		return ""
	}
	var rows []launchRow
	add := func(label, value, key string) {
		rows = append(rows, launchRow{label: label, value: value + isSaved(key)})
	}

	if spec := plan.Spec; spec != nil {
		if spec.CpusPerRank > 0 {
			add("CPUs", fmt.Sprint(spec.CpusPerRank), "cpu")
		}
		if mb := spec.GetMemPerNodeMB(); mb > 0 {
			add("Memory", units.FormatSizeInput(mb), "mem")
		}
		if spec.Time > 0 {
			add("Walltime", units.FormatTimeDetail(spec.Time), "time")
		}
		if gpu := helper.FormatGpuSpec(spec); gpu != "" {
			add("GPU", gpu, "gpu")
		}
	}
	if plan.Scheduler != nil {
		account, partition := opts.Account, opts.Partition
		if account == "" {
			account = scheduler.Account()
		}
		if partition == "" {
			partition = scheduler.Partition()
		}
		add("Account", orDefault(account), "account")
		add("Partition", orDefault(partition), "partition")
	}

	cwd := opts.CWD
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	add("Directory", HomeRelative(cwd), "")
	if opts.NoProject {
		add("Project", "ignored", "")
	}

	var inUse *helper.ErrEnvInUse
	var envMissing *helper.ErrEnvMissing
	var lacking *helper.ErrMissingPackages
	switch {
	case errors.As(problem, &envMissing):
		add("Env", "missing", "")
	case errors.As(problem, &inUse):
		add("Env", relativeTo(cwd, opts.EnvImg)+" in use", "")
	case errors.As(problem, &lacking):
		add("Env", relativeTo(cwd, opts.EnvImg)+" lacks packages", "")
	case opts.EnvImg != "":
		add("Env", relativeTo(cwd, opts.EnvImg), "")
	}
	overlays := opts.Overlays
	if plan.ContainerCmd != "" {
		overlays = plan.UserOverlays
	}
	if len(overlays) > 0 {
		add("Overlay", strings.Join(overlays, ", "), "")
	}

	prepare := plan.Prepare
	var installs []string
	if prepare.Base != "" {
		installs = append(installs, prepare.Base)
	}
	installs = append(append(installs, prepare.Pins...), prepare.Overlays...)
	if len(installs) > 0 {
		add("Job installs", strings.Join(installs, ", "), "")
	}
	for _, v := range plan.EnvVars {
		add("Job sets", notation.FormatAssignment(v.Key, v.Value, "")+" in "+filepath.Base(opts.EnvImg)+".env", "")
	}

	var missing *helper.ErrMissingValues
	errors.As(problem, &missing)
	for _, d := range helper.SlotsAt(plan.Header.Slots, opts.CWD) {
		label := "Slot " + d.Name
		if missing != nil {
			if i := indexSlot(missing, d.Name); i >= 0 {
				rows = append(rows, launchRow{label: label, value: "missing", choices: missing.Slots[i].Choices})
				continue
			}
		}
		for _, m := range plan.Slots {
			if m.Binding.Name == d.Name {
				value := m.Name
				if value == "" {
					value = m.Binding.Requested
				}
				add(label, value, helper.SlotConfigKey(d.Name))
			}
		}
	}
	for _, p := range plan.Header.Params {
		label := "Param " + p.Name
		if missing != nil && slicesIndexParam(missing, p.Name) {
			rows = append(rows, launchRow{label: label, value: "missing", choices: p.Values})
			continue
		}
		value, ok := plan.Params[p.Name]
		switch {
		case !ok:
			continue
		case value == "":
			value = "(none)"
		}
		add(label, value, helper.ParamConfigKey(p.Name))
	}

	labelW, valueW := 0, 0
	for _, r := range rows {
		labelW = max(labelW, len(r.label))
		if len(r.choices) > 0 {
			valueW = max(valueW, len(r.value))
		}
	}
	fmt.Fprintf(w, "%s launch settings:\n", opts.ScriptName)
	for _, r := range rows {
		line := fmt.Sprintf("  %-*s  %s", labelW, r.label, r.value)
		if len(r.choices) > 0 {
			indent := 2 + labelW + 2 + valueW + 3
			choices := helper.FormatChoices(r.choices, max(width-indent, 0), indent)
			line = fmt.Sprintf("  %-*s  %-*s   %s", labelW, r.label, valueW, r.value, choices)
		}
		fmt.Fprintln(w, line)
	}
}

func indexSlot(m *helper.ErrMissingValues, name string) int {
	for i, d := range m.Slots {
		if d.Name == name {
			return i
		}
	}
	return -1
}

func slicesIndexParam(m *helper.ErrMissingValues, name string) bool {
	for _, p := range m.Params {
		if p.Name == name {
			return true
		}
	}
	return false
}

func orDefault(v string) string {
	if v == "" {
		return "(scheduler default)"
	}
	return v
}

// relativeTo writes path relative to dir when it lies under it, as ./name, and as given otherwise.
func relativeTo(dir, path string) string {
	if rel, err := filepath.Rel(dir, path); err == nil && !strings.HasPrefix(rel, "..") && filepath.IsAbs(path) {
		return "./" + rel
	}
	return path
}

// HomeRelative writes a path under the user's home as ~/..., and any other path as it is.
func HomeRelative(path string) string {
	home, err := utils.RealHome()
	if err != nil || home == "" {
		return path
	}
	if rest, ok := strings.CutPrefix(path, strings.TrimRight(home, "/")+"/"); ok {
		return "~/" + rest
	}
	return path
}

// ConfirmStart asks `Start? [Y/n]` and reports whether to start. An empty answer, y and yes start. Anything else does not, nor does ended input.
func ConfirmStart(ctx context.Context) (bool, error) {
	start := utils.ConfirmDefaultYes(ctx, os.Stdout, "Start? [Y/n] ")
	return start, ctx.Err()
}

// SingletonRunning prints the link of the instance of a singleton helper that already runs, and returns the refusal.
func SingletonRunning(name string, running []*helper.HelperRun, serverPort int) error {
	for _, r := range running {
		if url := r.AccessURL(serverPort); url != "" {
			utils.PrintMessage("  %s", server.TokenLink(url))
		}
	}
	return fmt.Errorf("%s is already running", name)
}
