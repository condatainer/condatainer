package build

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// chainScheduler records what each job waits for, and refuses the job whose script name starts with refuse.
type chainScheduler struct {
	model.Client
	refuse string
	calls  []string
}

func (s *chainScheduler) Kind() *model.Kind { return scheduler.KindOf(model.SchedulerSLURM) }

func (s *chainScheduler) Submit(_ context.Context, script string, deps []model.Dependency) (model.JobID, error) {
	name := filepath.Base(script)
	if s.refuse != "" && strings.HasPrefix(name, s.refuse) {
		return model.JobID{}, errors.New("queue closed")
	}
	s.calls = append(s.calls, fmt.Sprintf("%s %v", strings.TrimSuffix(name, ".sbatch"), deps))
	return model.JobID{Job: fmt.Sprint(len(s.calls))}, nil
}

// A chain of builds is submitted in order, each waiting for the ones it needs. A build with no job keeps no lock.
func TestAChainOfBuildsIsOneGraph(t *testing.T) {
	for name, tc := range map[string]struct {
		refuse string
		held   string // a build another process holds
		calls  []string
		locks  []string
	}{
		"all taken":      {calls: []string{"a--1 []", "b--1 []", "c--1 [{afterok [1 2]}]"}, locks: []string{"a--1", "b--1", "c--1"}},
		"second refused": {refuse: "b--1", calls: []string{"a--1 []"}, locks: []string{"a--1"}},
		"last held":      {held: "c--1", locks: []string{"c--1"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			sched := &chainScheduler{refuse: tc.refuse}
			useScheduler(t, sched)
			bg := &BuildGraph{ctx: t.Context(), scheduler: sched, graph: map[string]*BuildObject{}, jobIDs: map[string]string{}}
			for _, node := range []struct {
				name string
				deps []string
			}{{"a/1", nil}, {"b/1", nil}, {"c/1", []string{"a/1", "b/1"}}} {
				obj := planNode(node.name, artifact.TypeOS, prebuiltNone, node.deps...)
				obj.buildType = BuildTypeDef
				obj.tgt = targetFor(filepath.Join(dir, strings.ReplaceAll(node.name, "/", "--")+".sqf"))
				obj.ws = workspaceFor(node.name, filepath.Join(dir, "tmp"), true)
				bg.graph[node.name] = obj
				bg.schedulerBuilds = append(bg.schedulerBuilds, obj)
			}
			if tc.held != "" {
				leaveLock(t, filepath.Join(dir, tc.held+".sqf"), BuildLockInfo{Runner: "local", Node: "cn009", PID: 31337}, true)
			}

			err := bg.runSchedulerStep()
			if (err != nil) != (tc.refuse != "" || tc.held != "") {
				t.Errorf("err = %v", err)
			}
			if !reflect.DeepEqual(sched.calls, tc.calls) || len(bg.jobIDs) != len(tc.calls) {
				t.Errorf("submitted %q, IDs %v; want %q", sched.calls, bg.jobIDs, tc.calls)
			}
			var locks []string
			for _, build := range []string{"a--1", "b--1", "c--1"} {
				if _, err := os.Stat(filepath.Join(dir, build+".sqf.lock")); err == nil {
					locks = append(locks, build)
				}
			}
			if !reflect.DeepEqual(locks, tc.locks) {
				t.Errorf("locks left = %v, want %v", locks, tc.locks)
			}
		})
	}
}
