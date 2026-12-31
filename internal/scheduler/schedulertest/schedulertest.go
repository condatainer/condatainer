// Package schedulertest is what the tests of several schedulers share.
package schedulertest

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/directive"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/utils"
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

// Tools is a directory with a program for each name in bodies, and the path of the file that gets a line with the arguments of each call.
func Tools(t *testing.T, bodies map[string]string) (dir, calls string) {
	t.Helper()
	dir = t.TempDir()
	calls = filepath.Join(dir, "calls")
	for name, body := range bodies {
		script := "#!/bin/sh\necho \"" + name + " $*\" >>'" + calls + "'\n" + body + "\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir, calls
}

// Fixture copies a file of testdata with every user replaced by the current one, and returns its path.
func Fixture(t *testing.T, name, user string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(string(data), user, utils.CurrentUsername())), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// CountCalls is how many lines the file of calls has.
func CountCalls(t *testing.T, calls string) int {
	t.Helper()
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(data), "\n")
}

// JobLine is what a test compares of a job: the ID, the state, and what the table says of why.
func JobLine(j model.JobInfo) string {
	line := j.ID.String() + " " + string(j.State)
	if j.Failure != "" {
		line += " " + j.Failure
	}
	if j.ExitCode != nil {
		line += " exit " + strconv.Itoa(*j.ExitCode)
	}
	if j.ExitSignal != nil {
		line += " signal " + strconv.Itoa(*j.ExitSignal)
	}
	for _, d := range j.DependsOn {
		line += " " + d.Type + ":" + d.JobID
		if d.Failed {
			line += "!"
		}
	}
	if j.Reason != "" {
		line += " (" + j.Reason + ")"
	}
	return line
}

// CheckJobs compares each job as a JobLine.
func CheckJobs(t *testing.T, jobs []model.JobInfo, want ...string) {
	t.Helper()
	got := make([]string, len(jobs))
	for i, j := range jobs {
		got[i] = JobLine(j)
	}
	for i := range max(len(got), len(want)) {
		switch {
		case i >= len(got):
			t.Errorf("no job for %q", want[i])
		case i >= len(want):
			t.Errorf("unexpected job %q", got[i])
		case got[i] != want[i]:
			t.Errorf("got  %q\nwant %q", got[i], want[i])
		}
	}
}
