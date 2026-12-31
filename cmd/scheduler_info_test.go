package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/settings/settingstest"
	"github.com/condatainer/condatainer/internal/testenv"
)

// runInfo runs `scheduler info` against sched and returns what it printed.
func runInfo(t *testing.T, sched model.Client, asJSON bool) string {
	t.Helper()
	scheduler.SetActiveScheduler(sched)
	t.Cleanup(scheduler.ClearActiveScheduler)
	schedulerInfoJSON = asJSON
	t.Cleanup(func() { schedulerInfoJSON = false })

	c := schedulerInfoCmd
	c.SetContext(context.Background())
	var out bytes.Buffer
	c.SetOut(&out)
	if err := runSchedulerInfo(c, nil); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// With no scheduler found the document has a scheduler whose status says so, and the problem.
func TestSchedulerInfoJSONWithNoScheduler(t *testing.T) {
	clearJobEnv(t)
	t.Setenv("PATH", t.TempDir())
	out := runInfo(t, nil, true)
	var doc struct {
		Scheduler map[string]any `json:"scheduler"`
		Problems  []struct {
			Message string `json:"message"`
		} `json:"problems"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(doc.Scheduler) != 1 || doc.Scheduler["status"] != "not_found" || len(doc.Problems) != 1 {
		t.Errorf("document = %+v, want only the status not_found, and one problem", doc)
	}
}

// The scheduler is shown with where it was found, what can be done with it, and what the commands support on it.
func TestSchedulerInfoText(t *testing.T) {
	clearJobEnv(t)
	t.Setenv("SLURM_JOB_ID", "1")
	inside := runInfo(t, partitionLister{}, false)
	clearJobEnv(t)
	for _, want := range []string{"Type:           FAKE", "Binary:         /fake/bin/fsub (found on PATH)", "Version:        1.0", "Inside a job", "Supports:       partitions\n", "Not supported:  jobs, cancel, dependencies, mpi\n"} {
		if !strings.Contains(inside, want) {
			t.Errorf("output lacks %q:\n%s", want, inside)
		}
	}
	settingstest.Override(t, "scheduler.bin", testenv.Executable(t, "sbatch"))
	real, err := scheduler.Find()
	if err != nil {
		t.Fatal(err)
	}
	text := runInfo(t, real, false)
	for _, want := range []string{"sbatch (scheduler.bin)", "Status:         Available", "Supports:       partitions, jobs, cancel, dependencies, mpi\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Not supported") {
		t.Errorf("Slurm supports everything:\n%s", text)
	}
}

// With no scheduler to ask, the reason is given when it is a setting that is wrong.
func TestSchedulerInfoWithNoScheduler(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if text := runInfo(t, nil, false); !strings.Contains(text, "Status:         Not found\n") {
		t.Errorf("output:\n%s", text)
	}
	settingstest.Override(t, "scheduler.type", "pbs")
	if text := runInfo(t, nil, false); !strings.Contains(text, "Not found (no job scheduler found: qsub is not on PATH)") {
		t.Errorf("output:\n%s", text)
	}
	settingstest.Override(t, "scheduler.type", "")
	settingstest.Override(t, "scheduler.bin", "/nonexistent/sbatch")
	if text := runInfo(t, nil, false); !strings.Contains(text, "Not found (scheduler.bin cannot be run here: /nonexistent/sbatch)") {
		t.Errorf("output:\n%s", text)
	}
}

func TestSchedulerInfoJSONInsideAJob(t *testing.T) {
	t.Setenv("SLURM_JOB_ID", "1")
	doc := runInfo(t, partitionLister{}, true)
	var got struct {
		Scheduler struct {
			Type   string `json:"type"`
			Status string `json:"status"`
		} `json:"scheduler"`
	}
	if err := json.Unmarshal([]byte(doc), &got); err != nil {
		t.Fatalf("%v\n%s", err, doc)
	}
	if got.Scheduler.Type != "fake" || got.Scheduler.Status != "inside_job" {
		t.Errorf("scheduler = %+v, want fake and inside_job", got.Scheduler)
	}
}
