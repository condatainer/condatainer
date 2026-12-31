package build

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/image/producer"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"time"
)

// lockScheduler is a SLURM that answers for the jobs it is told about and submits job "77". Nothing else of it is reached.
type lockScheduler struct {
	model.Client
	jobs      map[string]model.JobState
	submitErr error
	atSubmit  func()
	submitted int
}

func (s *lockScheduler) Kind() *model.Kind {
	return scheduler.KindOf(model.SchedulerSLURM)
}

func (s *lockScheduler) States(_ context.Context, ids []model.JobID) (map[model.JobID]model.JobState, error) {
	states := map[model.JobID]model.JobState{}
	for _, id := range ids {
		state, ok := s.jobs[id.String()]
		if !ok {
			return nil, errors.New("the controller did not answer")
		}
		states[id] = state
	}
	return states, nil
}

func (s *lockScheduler) Submit(context.Context, string, []model.Dependency) (model.JobID, error) {
	s.submitted++
	if s.atSubmit != nil {
		s.atSubmit()
	}
	return model.JobID{Job: "77"}, s.submitErr
}

func useScheduler(t *testing.T, s model.Client) {
	t.Helper()
	previous := scheduler.ActiveScheduler()
	scheduler.SetActiveScheduler(s)
	t.Cleanup(func() { scheduler.SetActiveScheduler(previous) })
}

// lockTarget serves one definition recipe, whose submission needs no micromamba, and returns where it installs.
func lockTarget(t *testing.T) (imagesDir, target string) {
	t.Helper()
	setTestSource(t, writeRecipe(t, "ubuntu24/tool.def", "Bootstrap: docker\nFrom: ubuntu:24.04\n"))
	imagesDir = t.TempDir()
	return imagesDir, filepath.Join(imagesDir, "ubuntu24--tool.sqf")
}

func planTool(t *testing.T, imagesDir string) *BuildObject {
	t.Helper()
	obj, err := NewBuildObject(context.Background(), "ubuntu24/tool", false, imagesDir, false)
	if err != nil {
		t.Fatalf("NewBuildObject: %v", err)
	}
	return obj
}

// submitJob submits obj as the only build of bg.
func submitJob(bg *BuildGraph, obj *BuildObject) error {
	bg.schedulerBuilds, bg.jobIDs = []*BuildObject{obj}, map[string]string{}
	return bg.runSchedulerStep()
}

// leaveLock writes the lock and the partial output of a producer, and holds the lock when its process is to look alive.
func leaveLock(t *testing.T, target string, info BuildLockInfo, held bool) (partial string) {
	t.Helper()
	if held {
		hold, err := acquireBuildLockFile(target+".lock", info)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { hold.Close() }) //nolint:errcheck
	} else {
		data := `{"runner":"` + info.Runner + `","job_id":"` + info.JobID + `","node":"cn009","pid":31337}`
		if err := os.WriteFile(target+".lock", []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		info.Node, info.PID = "cn009", 31337
	}
	partial = preparedPathFor(target, info)
	if err := os.WriteFile(partial, []byte("half an image"), 0o644); err != nil {
		t.Fatal(err)
	}
	return partial
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	return string(data)
}

// A lock whose owner may still be building survives a build and a submission, with its partial output.
func TestALiveLockIsNeverCleared(t *testing.T) {
	for name, tc := range map[string]struct {
		info BuildLockInfo
		held bool
	}{
		"a running local build":    {BuildLockInfo{Runner: "local", Node: "cn009", PID: 31337}, true},
		"a submission in progress": {BuildLockInfo{Runner: "SLURM", Node: "cn009", PID: 31337}, true},
		"a pending job":            {BuildLockInfo{Runner: "SLURM", JobID: "11"}, false},
		"a running job":            {BuildLockInfo{Runner: "SLURM", JobID: "12"}, false},
		"a held job":               {BuildLockInfo{Runner: "SLURM", JobID: "14"}, false},
		"a suspended job":          {BuildLockInfo{Runner: "SLURM", JobID: "15"}, false},
		"a job nobody answers for": {BuildLockInfo{Runner: "SLURM", JobID: "13"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			sched := &lockScheduler{jobs: map[string]model.JobState{
				"11": model.JobPending, "12": model.JobRunning, "14": model.JobHeld, "15": model.JobSuspended,
			}}
			useScheduler(t, sched)
			imagesDir, target := lockTarget(t)
			// Planned first: the lock appears between the plan and its run.
			obj := planTool(t, imagesDir)
			partial := leaveLock(t, target, tc.info, tc.held)
			before := readFile(t, target+".lock")

			if _, err := obj.createBuildLock(t.Context()); err == nil {
				t.Error("a local build took the lock")
			}
			bg := &BuildGraph{ctx: t.Context(), scheduler: sched}
			if err := submitJob(bg, obj); err == nil || sched.submitted != 0 {
				t.Errorf("submitted %d jobs, err = %v", sched.submitted, err)
			}
			if _, err := NewBuildObject(t.Context(), "ubuntu24/tool", false, imagesDir, false); err == nil {
				t.Error("planning accepted the locked target")
			} else if id := tc.info.JobID; id != "" && !strings.Contains(err.Error(), "job "+id) {
				t.Errorf("the refusal does not name job %s: %v", id, err)
			}

			if got := readFile(t, target+".lock"); got != before {
				t.Errorf("the lock changed:\n%s\n%s", before, got)
			}
			readFile(t, partial)
		})
	}
}

// A lock whose owner is gone is left by planning, and replaced by the local build or the job that starts over it.
func TestAnAbandonedLockIsReplaced(t *testing.T) {
	for name, info := range map[string]BuildLockInfo{
		"a killed local build":      {Runner: "local"},
		"an interrupted submission": {Runner: "SLURM"},
		"a finished job":            {Runner: "SLURM", JobID: "11"},
		"a failed or cancelled job": {Runner: "SLURM", JobID: "12"},
	} {
		for _, submits := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, submits=%v", name, submits), func(t *testing.T) {
				sched := &lockScheduler{jobs: map[string]model.JobState{
					"11": model.JobSuccess, "12": model.JobFailed,
				}}
				useScheduler(t, sched)
				imagesDir, target := lockTarget(t)
				partial := leaveLock(t, target, info, false)
				before := readFile(t, target+".lock")

				obj := planTool(t, imagesDir)
				if got := readFile(t, target+".lock"); got != before {
					t.Fatalf("planning changed the lock: %s", got)
				}
				readFile(t, partial)

				runner, job := "local", ""
				if submits {
					runner, job = "SLURM", "77"
					bg := &BuildGraph{ctx: t.Context(), scheduler: sched}
					if err := submitJob(bg, obj); err != nil {
						t.Fatalf("submitJob: %v", err)
					}
				} else {
					if _, err := obj.createBuildLock(t.Context()); err != nil {
						t.Fatalf("createBuildLock: %v", err)
					}
					defer obj.Cleanup(false) //nolint:errcheck
					defer obj.removeBuildLock()
				}
				lock, err := readBuildLockFile(target + ".lock")
				if err != nil || lock.Runner != runner || lock.JobID != job {
					t.Errorf("lock = %+v, %v; want %s %s", lock, err, runner, job)
				}
				if _, err := os.Stat(partial); !os.IsNotExist(err) {
					t.Error("the abandoned output survived")
				}
			})
		}
	}
}

// The lock is held while the scheduler takes the job, stays with the job it took, and goes with one it refused.
func TestSubmissionLocksTheTarget(t *testing.T) {
	for name, refused := range map[string]error{"accepted": nil, "refused": errors.New("queue closed")} {
		t.Run(name, func(t *testing.T) {
			sched := &lockScheduler{submitErr: refused, jobs: map[string]model.JobState{"77": model.JobPending}}
			useScheduler(t, sched)
			imagesDir, target := lockTarget(t)
			obj, second := planTool(t, imagesDir), planTool(t, imagesDir)
			bg := &BuildGraph{ctx: t.Context(), scheduler: sched}

			sched.atSubmit = func() {
				if _, err := second.createBuildLock(t.Context()); err == nil {
					t.Error("another build took the target during the submission")
				}
			}
			err := submitJob(bg, obj)
			sched.atSubmit = nil

			if refused != nil {
				if err == nil {
					t.Fatal("a refused submission reported success")
				}
				if _, err := os.Stat(target + ".lock"); !os.IsNotExist(err) {
					t.Error("the lock of a refused job stayed")
				}
				return
			}
			if err != nil {
				t.Fatalf("submitJob: %v", err)
			}
		})
	}
}

// A local build holds a lock of its own, and a job takes over the one it was submitted under, also on a node with no scheduler command.
func TestABuildHoldsTheLock(t *testing.T) {
	for name, tc := range map[string]struct {
		job       string
		noCommand bool
		submitted *BuildLockInfo
		runner    string
	}{
		"local":                 {runner: "local"},
		"a job":                 {job: "77", submitted: &BuildLockInfo{Runner: "SLURM", JobID: "77"}, runner: "SLURM"},
		"a job, without sbatch": {job: "77", noCommand: true, submitted: &BuildLockInfo{Runner: "SLURM", JobID: "77"}, runner: "SLURM"},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.job != "" {
				t.Setenv("SLURM_JOB_ID", tc.job)
			}
			useScheduler(t, &lockScheduler{jobs: map[string]model.JobState{"77": model.JobRunning}})
			if tc.noCommand {
				scheduler.ClearActiveScheduler()
			}
			imagesDir, target := lockTarget(t)
			if tc.submitted != nil {
				leaveLock(t, target, *tc.submitted, false)
			}
			obj, second := planTool(t, imagesDir), planTool(t, imagesDir)

			if _, err := obj.createBuildLock(t.Context()); err != nil {
				t.Fatalf("createBuildLock: %v", err)
			}
			defer obj.Cleanup(false) //nolint:errcheck
			lock, err := readBuildLockFile(target + ".lock")
			if err != nil || lock.Runner != tc.runner || lock.JobID != tc.job || lock.PID != os.Getpid() {
				t.Errorf("lock = %+v, %v", lock, err)
			}
			if tc.job == "" {
				if _, err := second.createBuildLock(t.Context()); err == nil {
					t.Error("a second build took a held target")
				}
			}

			obj.removeBuildLock()
			if _, err := os.Stat(target + ".lock"); !os.IsNotExist(err) {
				t.Error("the lock outlived the build")
			}
		})
	}
}

// A second plan of the same run waits for the job the first one submitted.
func TestAJobThisProcessSubmittedIsWaitedFor(t *testing.T) {
	sched := &lockScheduler{jobs: map[string]model.JobState{"77": model.JobPending}}
	useScheduler(t, sched)
	imagesDir, _ := lockTarget(t)
	bg := &BuildGraph{ctx: t.Context(), scheduler: sched}
	if err := submitJob(bg, planTool(t, imagesDir)); err != nil {
		t.Fatalf("submitJob: %v", err)
	}

	again := planTool(t, imagesDir)
	later := &BuildGraph{ctx: t.Context(), scheduler: sched, jobIDs: map[string]string{}}
	later.splitWork([]*BuildObject{again}, true)
	if err := later.runSchedulerStep(); err != nil {
		t.Fatalf("runSchedulerStep: %v", err)
	}
	if got := later.jobIDs[again.NameVersion()]; got != "77" || sched.submitted != 1 {
		t.Errorf("job = %q after %d submissions, want 77 after 1", got, sched.submitted)
	}
}

// A waiting build takes the lock a running holder gives up, and skips what that holder installed.
func TestAWaitingBuildFollowsTheHolder(t *testing.T) {
	previous := producer.AwaitInterval
	producer.AwaitInterval = time.Millisecond
	t.Cleanup(func() { producer.AwaitInterval = previous })
	for name, installs := range map[string]bool{"the holder failed": false, "the holder installed it": true} {
		t.Run(name, func(t *testing.T) {
			imagesDir, target := lockTarget(t)
			holder, obj := planTool(t, imagesDir), planTool(t, imagesDir)
			if _, err := holder.createBuildLock(t.Context()); err != nil {
				t.Fatal(err)
			}
			time.AfterFunc(20*time.Millisecond, func() {
				if installs {
					os.WriteFile(target, []byte("overlay"), 0o644) //nolint:errcheck
				}
				holder.removeBuildLock()
			})

			skip, err := obj.createBuildLock(WithLockWait(t.Context()))
			if err != nil || skip != installs {
				t.Fatalf("skip = %v, err = %v; want skip %v", skip, err, installs)
			}
			if _, err := os.Stat(target + ".lock"); os.IsNotExist(err) != installs {
				t.Errorf("lock present = %v", err == nil)
			}
			obj.removeBuildLock()
		})
	}
}
