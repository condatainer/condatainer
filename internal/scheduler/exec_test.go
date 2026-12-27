package scheduler

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A failed query reports what the scheduler printed, which says why it failed.
func TestQueryFailureReportsTheCommandOutput(t *testing.T) {
	const said = "the controller timed out"
	fake := filepath.Join(t.TempDir(), "tool")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho '"+said+"' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for name, query := range map[string]func() error{
		"slurm partitions": func() error { _, _, err := (&SlurmScheduler{sinfoCommand: fake}).getPartitions(ctx); return err },
		"lsf hosts":        func() error { _, _, err := (&LsfScheduler{lshostsBin: fake}).getHostResources(ctx); return err },
		"lsf queues":       func() error { _, err := (&LsfScheduler{bqueuesBin: fake}).getQueueLimits(ctx, 0, 0, nil); return err },
		"lsf gpus":         func() error { _, err := (&LsfScheduler{lshostsBin: fake}).getGpuInfo(ctx); return err },
		"pbs nodes":        func() error { _, _, err := (&PbsScheduler{pbsnodesBin: fake}).getNodeInfoByQueue(ctx); return err },
		"pbs queues":       func() error { _, err := (&PbsScheduler{qstatBin: fake}).getQueueLimits(ctx); return err },
		"htcondor nodes":   func() error { _, err := (&HTCondorScheduler{condorStatusBin: fake}).getNodeAndGpuInfo(ctx); return err },
	} {
		if err := query(); err == nil || !strings.Contains(err.Error(), said) {
			t.Errorf("%s: error = %v, want it to hold %q", name, err, said)
		}
	}
}

func TestWithOutputKeepsTheErrorWhenNothingWasPrinted(t *testing.T) {
	err := os.ErrNotExist
	if got := withOutput(err, []byte(" \n")); got != err {
		t.Errorf("withOutput = %v, want the error itself", got)
	}
}

// fakeTool is a program that runs body.
func fakeTool(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tool")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func setCommandTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	old := DefaultCommandTimeout
	DefaultCommandTimeout = d
	t.Cleanup(func() { DefaultCommandTimeout = old })
}

// A site's wrapper script runs the real tool as a child, which keeps the output open after the wrapper is stopped.
func TestTimeoutEndsTheWaitForAWrappersChild(t *testing.T) {
	setCommandTimeout(t, 100*time.Millisecond)
	start := time.Now()
	_, err := runCommand(context.Background(), "SLURM", "submit", fakeTool(t, "sleep 20\necho done"))
	var timeout *TimeoutError
	if !errors.As(err, &timeout) {
		t.Errorf("error = %v, want a TimeoutError", err)
	}
	if took := time.Since(start); took > 15*time.Second {
		t.Errorf("returned after %s, want about the timeout", took)
	}
}

func TestCallerDeadlineIsNotTheConfiguredTimeout(t *testing.T) {
	for _, configured := range []time.Duration{0, time.Minute} {
		setCommandTimeout(t, configured)
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_, err := runCommand(ctx, "SLURM", "job-status", fakeTool(t, "exec sleep 20"))
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("timeout %s: error = %v, want the caller's deadline", configured, err)
		}
	}
}

func TestCommandThatLeavesAChildKeepsItsOutput(t *testing.T) {
	out, err := runCommand(context.Background(), "SLURM", "submit", fakeTool(t, "sleep 20 &\necho 12"))
	if err != nil || strings.TrimSpace(string(out)) != "12" {
		t.Errorf("output = %q, %v; want 12", out, err)
	}
}

func TestPbsJobIDIsReadApartFromNotes(t *testing.T) {
	for said, want := range map[string]string{
		"echo 123.server":    "123.server",
		"echo '123[].srv-1'": "123[].srv-1",
		"echo 'qsub: 2 nodes were added' >&2; echo 7.server; echo '3 credits left'": "7.server",
	} {
		id, err := (&PbsScheduler{qsubBin: fakeTool(t, said)}).Submit(context.Background(), "job.pbs", nil)
		if err != nil || id != want {
			t.Errorf("%s: id = %q, %v; want %q", said, id, err, want)
		}
	}
	_, err := (&PbsScheduler{qsubBin: fakeTool(t, "echo no job here")}).Submit(context.Background(), "job.pbs", nil)
	if !errors.Is(err, ErrJobIDParseFailed) {
		t.Errorf("no ID: error = %v, want ErrJobIDParseFailed", err)
	}
}

func TestPbsDisabledQueueIsLeftOut(t *testing.T) {
	qstat := fakeTool(t, `cat <<'E'
Queue: old
    enabled = False
    resources_max.walltime = 01:00:00
    resources_max.ncpus = 4

Queue: work
    resources_max.ncpus = 8
    enabled = True
E`)
	limits, err := (&PbsScheduler{qstatBin: qstat}).getQueueLimits(context.Background())
	if err != nil || len(limits) != 1 || limits[0].Partition != "work" || limits[0].MaxCpusPerNode != 8 {
		t.Errorf("limits = %+v, %v; want only work with 8 CPUs", limits, err)
	}
}

func TestCudaDeviceCountEndsAtNoDevice(t *testing.T) {
	for value, want := range map[string]int{"0": 1, "0,1": 2, "GPU-a,GPU-b": 2, "NoDevFiles": 0, "-1": 0, "0,-1,1": 1} {
		t.Setenv("CUDA_VISIBLE_DEVICES", value)
		if got := getCudaDeviceCount(); got == nil || *got != want {
			t.Errorf("%q: count = %v, want %d", value, got, want)
		}
	}
}

// A cluster that does not answer says why, and is asked again the next time.
func TestClusterInfoFailureIsNotRemembered(t *testing.T) {
	down := fakeTool(t, "echo 'cannot reach the server' >&2; exit 1")
	pbs := &PbsScheduler{pbsnodesBin: down, qstatBin: down}
	lsf := &LsfScheduler{lshostsBin: down, bqueuesBin: down}
	condor := &HTCondorScheduler{condorStatusBin: down}
	for _, s := range []Scheduler{pbs, lsf, condor} {
		if _, err := s.GetClusterInfo(context.Background()); err == nil || !strings.Contains(err.Error(), "cannot reach the server") {
			t.Errorf("%s: error = %v, want the tool's message", s.GetType(), err)
		}
	}
	condor.condorStatusBin = fakeTool(t, "echo 8 16000 undefined node1")
	if info, err := condor.GetClusterInfo(context.Background()); err != nil || info.MaxCpusPerNode != 8 {
		t.Errorf("after the pool came back: %+v, %v", info, err)
	}
}

func TestPbsQueuesKeepWhatTheNodesDoNotTell(t *testing.T) {
	pbs := &PbsScheduler{
		pbsnodesBin: fakeTool(t, "exit 1"),
		qstatBin:    fakeTool(t, "echo 'Queue: work'; echo '    enabled = True'"),
	}
	info, err := pbs.GetClusterInfo(context.Background())
	if err != nil || len(info.Limits) != 1 {
		t.Errorf("info = %+v, %v; want the queue", info, err)
	}
	if pbs.cachedClusterInfo != nil {
		t.Error("a partial answer is remembered")
	}
}

func TestPbsNodeWithNoQueueServesTheOtherQueues(t *testing.T) {
	pbs := &PbsScheduler{
		pbsnodesBin: fakeTool(t, `cat <<'E'
n1
     state = free
     resources_available.ncpus = 32
     resources_available.mem = 64gb
     resources_available.ngpus = 2

n2
     state = free
     queue = own
     resources_available.ncpus = 8
     resources_available.mem = 16gb
E`),
		qstatBin: fakeTool(t, "for q in own work; do echo \"Queue: $q\"; echo '    enabled = True'; done"),
	}
	info, err := pbs.GetClusterInfo(context.Background())
	if err != nil || len(info.Limits) != 2 {
		t.Fatalf("info = %+v, %v", info, err)
	}
	own, work := info.Limits[0], info.Limits[1]
	if own.MaxCpusPerNode != 8 || own.MaxGpus != 0 {
		t.Errorf("a queue with its own nodes: %+v, want 8 CPUs and no GPU", own)
	}
	if work.MaxCpusPerNode != 32 || work.MaxMemMBPerNode != 64*1024 || work.MaxGpus != 2 {
		t.Errorf("a queue without: %+v, want 32 CPUs, 64 GB and 2 GPUs", work)
	}
	if len(info.AvailableGpus) != 1 || info.AvailableGpus[0].Partition != "work" {
		t.Errorf("GPUs = %+v, want them under work", info.AvailableGpus)
	}
}
