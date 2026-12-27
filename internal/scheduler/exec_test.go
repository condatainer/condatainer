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
		"lsf hosts":        func() error { _, _, err := (&LsfScheduler{lshostsBin: fake}).getHostResources(); return err },
		"lsf queues":       func() error { _, err := (&LsfScheduler{bqueuesBin: fake}).getQueueLimits(0, 0, nil); return err },
		"lsf gpus":         func() error { _, err := (&LsfScheduler{lshostsBin: fake}).getGpuInfo(); return err },
		"pbs nodes":        func() error { _, _, err := (&PbsScheduler{pbsnodesBin: fake}).getNodeInfoByQueue(); return err },
		"pbs queues":       func() error { _, err := (&PbsScheduler{qstatBin: fake}).getQueueLimits(nil, nil); return err },
		"htcondor nodes":   func() error { _, err := (&HTCondorScheduler{condorStatusBin: fake}).getNodeAndGpuInfo(); return err },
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
	limits, err := (&PbsScheduler{qstatBin: qstat}).getQueueLimits(nil, nil)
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
