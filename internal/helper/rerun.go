package helper

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/utils/units"
)

// FinishedRuns lists a helper's finished runs, one per run id, the one that ended last first.
//   - A run is finished when its status is done or failed. Its last record in the history is the one kept.
//   - The position in this list, counted from 1, is what --rerun takes.
func FinishedRuns(name string) []*HelperRun {
	runs, _ := LoadHistory()
	last := make(map[string]*HelperRun, len(runs))
	for _, r := range runs {
		last[r.ID] = r
	}
	var out []*HelperRun
	for _, r := range last {
		if r.Name == name && (r.Status == "done" || r.Status == "failed") {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if a, b := finishedAt(out[i]), finishedAt(out[j]); !a.Equal(b) {
			return a.After(b)
		}
		return out[i].ID > out[j].ID
	})
	return out
}

// FindRerun is the run a --rerun value names, for the helper name.
//   - A value of digits only counts the helper's finished runs, as FinishedRuns lists them, from 1.
//   - Any other value is a run id, of this helper, finished or not.
func FindRerun(name, ref string) (*HelperRun, error) {
	if n, err := strconv.Atoi(ref); err == nil && strings.Trim(ref, "0123456789") == "" {
		if runs := FinishedRuns(name); n >= 1 && n <= len(runs) {
			return runs[n-1], nil
		}
	} else if r := HistoryEntryForID(ref); r != nil && r.Name == name {
		return r, nil
	}
	return nil, fmt.Errorf("run %s of %s missing", ref, name)
}

// ApplyHistoryRun copies a past run's settings into opts: its directory, resources, account, partition, env overlay, overlays, slots, parameters and whether it ignored the project.
//   - A setting the run did not record is left as it is.
//   - Its slots are the ones the script declares now, and a parameter the script no longer declares, or a value it no longer takes, is dropped, so that parameter takes its default.
func ApplyHistoryRun(opts *RunOptions, r *HelperRun) {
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
		distro, _ := SlotDistro(opts.CWD, opts.NoProject)
		opts.Slots = RestoreSlots(h.Slots, r.Slots, distro)
	}
	opts.Params = map[string]string{}
	for _, p := range h.Params {
		v, ok := r.Params[p.Name]
		if ok && (v == "" || len(p.Values) == 0 || slices.Contains(p.Values, v)) {
			opts.Params[p.Name] = v
		}
	}
}
