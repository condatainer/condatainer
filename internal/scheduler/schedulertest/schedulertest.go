// Package schedulertest is what the tests of several schedulers share.
package schedulertest

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/directive"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// CaptureEnvNotes records what the user would be told was overridden.
func CaptureEnvNotes(t *testing.T) *[]string {
	t.Helper()
	var notes []string
	prev := directive.NoteEnvOverride
	directive.NoteEnvOverride = func(theirs, ours string) { notes = append(notes, theirs+" -> "+ours) }
	t.Cleanup(func() { directive.NoteEnvOverride = prev })
	return &notes
}

// FakeTool is a program that runs body.
func FakeTool(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tool")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// CheckNoAnswer checks that a scheduler whose tools fail in words of their own gave no answer.
//   - Its job is not taken as gone, and its cancel not as sent.
//   - A deadline of the caller is no answer either.
func CheckNoAnswer(t *testing.T, k *model.Kind, stateTool, cancelTool string) {
	t.Helper()
	dir := t.TempDir()
	tool := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tool(k.Submit, "")
	tool(stateTool, "echo 'no answer' >&2; exit 1")
	tool(cancelTool, "echo 'no answer' >&2; exit 1")
	s := k.Open(filepath.Join(dir, k.Submit))
	if state, err := model.StateOf(context.Background(), s, "12"); err == nil || state != model.JobUnknown || !strings.Contains(err.Error(), "no answer") {
		t.Errorf("state %v, %v; want unknown and the tool's message", state, err)
	}
	if err := model.CancelOne(context.Background(), s, "12"); err == nil || !strings.Contains(err.Error(), "no answer") {
		t.Errorf("cancel = %v; want the tool's message", err)
	}
	tool(stateTool, "exec sleep 5")
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if state, err := model.StateOf(ctx, s, "12"); err == nil || state != model.JobUnknown {
		t.Errorf("a caller's deadline: %v, %v", state, err)
	}
}

// HybridSpec is a job of 4 ranks with 2 CPUs on each of 2 nodes.
func HybridSpec() *model.ResourceSpec {
	return &model.ResourceSpec{Nodes: 2, Ranks: 8, RanksPerNode: 4, CpusPerRank: 2, MemPerNodeMB: 16384}
}
