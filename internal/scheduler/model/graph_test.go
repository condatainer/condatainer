package model

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// graphClient takes every script but those of refuse, and numbers its jobs from 1.
type graphClient struct {
	Client
	refuse string
	noID   bool // takes the refused script, and its ID is unknown
	calls  []string
}

func (c *graphClient) Kind() *Kind { return &Kind{} }

func (c *graphClient) Submit(_ context.Context, script string, deps []Dependency) (JobID, error) {
	if script == c.refuse && c.noID {
		return JobID{}, JobIDUnknown(nil)
	}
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

// A refused job leaves neither its script nor its submit file. An interrupted submission leaves both, as does a job that was taken, with an ID or without.
func TestSubmitGraphRemovesTheScriptOfARefusedJob(t *testing.T) {
	for name, tc := range map[string]struct{ refused, interrupted, noID, kept bool }{
		"taken":       {kept: true},
		"refused":     {refused: true},
		"interrupted": {refused: true, interrupted: true, kept: true},
		"without ID":  {refused: true, noID: true, kept: true},
	} {
		dir := t.TempDir()
		run, submit := filepath.Join(dir, "a--1.0.sh"), filepath.Join(dir, "a--1.0.sub")
		for _, path := range []string{run, submit} {
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithCancel(t.Context())
		if tc.interrupted {
			cancel()
		}
		c := &subClient{}
		if tc.refused {
			c.refuse, c.noID = submit, tc.noID
		}
		SubmitGraph(ctx, c, Graph{Jobs: []Node{{Name: "a", Script: script(submit)}}}, func(Node, JobID, error) error { return nil }) //nolint:errcheck
		cancel()
		for _, path := range []string{run, submit} {
			if _, err := os.Stat(path); (err == nil) != tc.kept {
				t.Errorf("%s: %s is there = %v, want %v", name, filepath.Base(path), err == nil, tc.kept)
			}
		}
	}
}

// subClient is a graphClient whose scheduler takes a submit file.
type subClient struct{ graphClient }

func (c *subClient) Kind() *Kind {
	return &Kind{Script: ScriptParts{Ext: ".sh", SubmitFile: func(*JobSpec, string) []byte { return nil }}}
}

// dagClient takes the jobs that wait for each other in one call, as job 90.
type dagClient struct {
	graphClient
	refuseAll bool
}

func (c *dagClient) SubmitGraph(_ context.Context, jobs []WrittenNode) (JobID, error) {
	if c.refuseAll {
		return JobID{}, errors.New("refused")
	}
	for _, job := range jobs {
		c.calls = append(c.calls, fmt.Sprintf("graph %s %v", job.Script, job.After))
	}
	return JobID{Job: "90"}, nil
}

func TestSubmitGraphGivesLinkedNodesToAGraphSubmitter(t *testing.T) {
	stop := errors.New("stop")
	for name, tc := range map[string]struct {
		refuseAll, stop bool
		afterJobs       []string // jobs submitted earlier that b waits for
		calls, report   []string
	}{
		"all taken": {
			calls:  []string{"graph a.sh []", "graph b.sh [a]", "d.sh []"},
			report: []string{"a 90", "b 90", "d 3"},
		},
		"the graph refused": {
			refuseAll: true,
			calls:     []string{"d.sh []"},
			report:    []string{"a refused", "b refused", "d 1"},
		},
		"one after an earlier job": {
			afterJobs: []string{"7"},
			calls:     []string{"graph a.sh []", "d.sh []"},
			report:    []string{"b refused", "a 90", "d 2"},
		},
		"one after an earlier job, the caller stops": {
			afterJobs: []string{"7"}, stop: true,
			report: []string{"b refused"},
		},
	} {
		c := &dagClient{refuseAll: tc.refuseAll}
		var report []string
		err := SubmitGraph(t.Context(), c, Graph{Jobs: []Node{
			{Name: "d", Script: script("d.sh")},
			{Name: "a", Script: script("a.sh")},
			{Name: "b", Script: script("b.sh"), After: []string{"a"}, AfterJobs: tc.afterJobs},
		}}, func(n Node, id JobID, err error) error {
			if err != nil {
				report = append(report, n.Name+" refused")
				if tc.stop {
					return stop
				}
				return nil
			}
			report = append(report, n.Name+" "+id.String())
			return nil
		})
		if errors.Is(err, stop) != tc.stop || !reflect.DeepEqual(c.calls, tc.calls) || !reflect.DeepEqual(report, tc.report) {
			t.Errorf("%s: %v\ncalls  %q\nreport %q", name, err, c.calls, report)
		}
	}
}
