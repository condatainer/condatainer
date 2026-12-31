package model

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
)

// graphClient takes every script but those of refuse, and numbers its jobs from 1.
type graphClient struct {
	Client
	refuse string
	calls  []string
}

func (c *graphClient) Submit(_ context.Context, script string, deps []Dependency) (JobID, error) {
	if script == c.refuse {
		return JobID{}, errors.New("refused")
	}
	c.calls = append(c.calls, fmt.Sprintf("%s %v", script, deps))
	return JobID{Job: fmt.Sprint(len(c.calls))}, nil
}

// script is a job script that is already written.
func script(path string) func() (string, error) {
	return func() (string, error) { return path, nil }
}

func TestSubmitGraphPassesTheIDsOfTheNodesBefore(t *testing.T) {
	g := Graph{Jobs: []Node{
		{Name: "a", Script: script("a.sh")},
		{Name: "b", Script: script("b.sh"), AfterJobs: []string{"70"}},
		{Name: "c", Script: script("c.sh"), After: []string{"a", "b"}, AfterJobs: []string{"71"}},
		{Name: "d", Script: script("d.sh")},
	}}
	stop := errors.New("stop")
	for name, tc := range map[string]struct {
		refuse        string
		stop          bool
		calls, report []string
		err           error
	}{
		"all taken": {
			calls:  []string{"a.sh []", "b.sh [{afterok [70]}]", "c.sh [{afterok [1 2 71]}]", "d.sh []"},
			report: []string{"a 1", "b 2", "c 3", "d 4"},
		},
		"one refused, the rest goes on": {
			refuse: "a.sh",
			calls:  []string{"b.sh [{afterok [70]}]", "d.sh []"},
			report: []string{"a refused", "b 1", "c no parent", "d 2"},
		},
		"one refused, the caller stops": {
			refuse: "b.sh", stop: true, err: stop,
			calls:  []string{"a.sh []"},
			report: []string{"a 1", "b refused"},
		},
	} {
		c := &graphClient{refuse: tc.refuse}
		var report []string
		err := SubmitGraph(t.Context(), c, g, func(n Node, id JobID, err error) error {
			switch {
			case errors.Is(err, ErrParentNotSubmitted):
				report = append(report, n.Name+" no parent")
			case err != nil:
				report = append(report, n.Name+" refused")
			default:
				report = append(report, n.Name+" "+id.String())
			}
			if err != nil && tc.stop {
				return stop
			}
			return nil
		})
		if !errors.Is(err, tc.err) || !reflect.DeepEqual(c.calls, tc.calls) || !reflect.DeepEqual(report, tc.report) {
			t.Errorf("%s: %v\ncalls  %q\nreport %q", name, err, c.calls, report)
		}
	}
}
