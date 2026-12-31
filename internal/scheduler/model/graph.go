package model

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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

// WrittenNode is a Node whose job script is written, as a GraphSubmitter takes it.
type WrittenNode struct {
	Name   string
	Script string   // the path to submit
	After  []string // the nodes it waits for, all among the jobs of the call
}

// ErrParentNotSubmitted is the error of a node that waits for one that was not submitted.
var ErrParentNotSubmitted = errors.New("a job it waits for was not submitted")

// SubmitGraph submits the jobs of g in order.
//   - done is called for each node as soon as it is settled, with the ID of its job or why there is none.
//   - A node that waits for one that was not submitted is not submitted, and gets ErrParentNotSubmitted.
//   - The script of a refused job is removed. An interrupted submission and one without an ID keep it, since the job may run.
//   - An error from done ends the graph and is returned. The nodes left are not submitted, and done is not called for them.
//   - A GraphSubmitter gets the nodes that wait for each other first and in one call, so they share an ID.
func SubmitGraph(ctx context.Context, s Client, g Graph, done func(Node, JobID, error) error) error {
	if gs, ok := s.(GraphSubmitter); ok {
		linked, alone := g.split()
		if err := submitLinked(ctx, s, gs, linked, done); err != nil {
			return err
		}
		g.Jobs = alone
	}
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

// split is the nodes that wait for another node or are waited for, and those that do neither.
func (g Graph) split() (linked, alone []Node) {
	parents := map[string]bool{}
	for _, node := range g.Jobs {
		for _, name := range node.After {
			parents[name] = true
		}
	}
	for _, node := range g.Jobs {
		if len(node.After) > 0 || parents[node.Name] {
			linked = append(linked, node)
		} else {
			alone = append(alone, node)
		}
	}
	return linked, alone
}

// submitLinked submits nodes in one call. Every script is written first, and a node without one is left out with the nodes that wait for it.
func submitLinked(ctx context.Context, s Client, gs GraphSubmitter, nodes []Node, done func(Node, JobID, error) error) error {
	var ready []Node
	var jobs []WrittenNode
	remove := func() {
		for _, job := range jobs {
			s.Kind().removeScript(job.Script)
		}
	}
	for _, node := range nodes {
		script, err := writeLinked(s.Kind(), node, jobs)
		if err == nil {
			ready, jobs = append(ready, node), append(jobs, WrittenNode{Name: node.Name, Script: script, After: node.After})
		} else if err := done(node, JobID{}, err); err != nil {
			remove()
			return err
		}
	}
	if len(jobs) == 0 {
		return nil
	}
	id, err := gs.SubmitGraph(ctx, jobs)
	if err != nil && ctx.Err() == nil && !errors.Is(err, ErrJobIDUnknown) {
		remove()
	}
	for _, node := range ready {
		if err := done(node, id, err); err != nil {
			return err
		}
	}
	return nil
}

// writeLinked writes the script of a node whose parents are all in jobs. A job submitted earlier cannot be waited for.
func writeLinked(k *Kind, node Node, jobs []WrittenNode) (string, error) {
	for _, name := range node.After {
		if !slices.ContainsFunc(jobs, func(job WrittenNode) bool { return job.Name == name }) {
			return "", fmt.Errorf("%w: %s", ErrParentNotSubmitted, name)
		}
	}
	if err := k.CheckDependencies([]Dependency{{Type: DependencyAfterOK, JobIDs: node.AfterJobs}}); err != nil {
		return "", err
	}
	return node.Script()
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
