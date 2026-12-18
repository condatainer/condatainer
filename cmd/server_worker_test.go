package cmd

import (
	"testing"

	"github.com/condatainer/condatainer/internal/settings"
)

func TestServerWorkerSocketIsOptional(t *testing.T) {
	f := serverWorkerCmd.Flags().Lookup("socket")
	if f == nil {
		t.Fatal("server worker has no --socket flag")
	}
	serverWorkerCmd.SetArgs(nil)
	if err := serverWorkerCmd.ValidateRequiredFlags(); err != nil {
		t.Errorf("server worker needs --socket: %v", err)
	}
}

func TestServerWorkerIdleFlagSetsTheKey(t *testing.T) {
	f := serverWorkerCmd.Flags().Lookup("idle")
	if f == nil {
		t.Fatal("server worker has no --idle flag")
	}
	if k, ok := settings.FlagKey(f); !ok || k.Name != "server.worker_idle" {
		t.Errorf("--idle sets %v, want server.worker_idle", k)
	}
	if err := f.Value.Set("soon"); err == nil {
		t.Error("--idle accepted a value that is not a time")
	}
	if err := f.Value.Set("0"); err != nil {
		t.Errorf("--idle refused 0: %v", err)
	}
}
