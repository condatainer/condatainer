package scheduler

import (
	"testing"

	"github.com/condatainer/condatainer/internal/scheduler/model"
)

func TestCheckDependencies(t *testing.T) {
	afterOK := []model.Dependency{{Type: model.DependencyAfterOK, JobIDs: []string{"1"}}}
	tests := []struct {
		name    string
		sched   model.SchedulerType
		deps    []model.Dependency
		wantErr bool
	}{
		{"none", model.SchedulerHTCondor, nil, false},
		{"no job IDs", model.SchedulerHTCondor, []model.Dependency{{Type: model.DependencyAfterOK}}, false},
		{"slurm afterok", model.SchedulerSLURM, afterOK, false},
		{"pbs afternotok", model.SchedulerPBS, []model.Dependency{{Type: model.DependencyAfterNotOK, JobIDs: []string{"1"}}}, false},
		{"lsf afterany", model.SchedulerLSF, []model.Dependency{{Type: model.DependencyAfterAny, JobIDs: []string{"1"}}}, false},
		{"unknown type", model.SchedulerLSF, []model.Dependency{{Type: "afterburner", JobIDs: []string{"1"}}}, true},
		{"htcondor refuses any", model.SchedulerHTCondor, afterOK, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := KindOf(tt.sched).CheckDependencies(tt.deps); (err != nil) != tt.wantErr {
				t.Errorf("CheckDependencies() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}
