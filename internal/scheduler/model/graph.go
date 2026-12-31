package model

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Graph is a group of jobs known before any of them is submitted. A node comes after the ones it waits for.
type Graph struct {
	Jobs []Node
}

// Node is one job of a Graph. It runs only once every job it waits for has succeeded.
type Node struct {
	Name      string                 // names it in this graph
	Script    func() (string, error) // writes the job script and returns its path, called right before the job is submitted
	After     []string               // the nodes it waits for
	AfterJobs []string               // the IDs of jobs submitted earlier that it waits for
}

// ErrParentNotSubmitted is the error of a node that waits for one that was not submitted.
var ErrParentNotSubmitted = errors.New("a job it waits for was not submitted")

// SubmitGraph submits the jobs of g in order.
//   - done is called for each node as soon as it is settled, with the ID of its job or why there is none.
//   - A node that waits for one that was not submitted is not submitted, and gets ErrParentNotSubmitted.
//   - The script of a refused job is removed. An interrupted submission and one without an ID keep it, since the job may run.
//   - An error from done ends the graph and is returned. The nodes left are not submitted, and done is not called for them.
func SubmitGraph(ctx context.Context, s Client, g Graph, done func(Node, JobID, error) error) error {
	ids := make(map[string]string, len(g.Jobs))
	for _, node := range g.Jobs {
		id, err := submitNode(ctx, s, node, ids)
		if err == nil {
			ids[node.Name] = id.String()
		}
		if err := done(node, id, err); err != nil {
			return err
		}
	}
	return nil
}

// submitNode submits one node. ids holds the jobs of the nodes submitted before it.
func submitNode(ctx context.Context, s Client, node Node, ids map[string]string) (JobID, error) {
	var after []string
	for _, name := range node.After {
		id, ok := ids[name]
		if !ok {
			return JobID{}, fmt.Errorf("%w: %s", ErrParentNotSubmitted, name)
		}
		after = append(after, id)
	}
	after = append(after, node.AfterJobs...)
	var deps []Dependency
	if len(after) > 0 {
		deps = []Dependency{{Type: DependencyAfterOK, JobIDs: after}}
	}
	script, err := node.Script()
	if err != nil {
		return JobID{}, err
	}
	id, err := s.Submit(ctx, script, deps)
	if err != nil && ctx.Err() == nil && !errors.Is(err, ErrJobIDUnknown) {
		s.Kind().removeScript(script)
	}
	return id, err
}

// removeScript removes the files of a job. submit is the one that was to be submitted.
func (k *Kind) removeScript(submit string) {
	os.Remove(submit) //nolint:errcheck
	if k.Script.SubmitFile != nil {
		os.Remove(strings.TrimSuffix(submit, filepath.Ext(submit)) + k.Script.Ext) //nolint:errcheck
	}
}
