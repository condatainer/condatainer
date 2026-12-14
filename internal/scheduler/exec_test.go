package scheduler

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
