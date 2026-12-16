package cmd

import "testing"

func TestServerWorkerNeedsASocket(t *testing.T) {
	if serverWorkerCmd.Flags().Lookup("socket") == nil {
		t.Fatal("server worker has no --socket flag")
	}
	serverWorkerCmd.SetArgs(nil)
	if err := serverWorkerCmd.ValidateRequiredFlags(); err == nil {
		t.Error("server worker started without --socket")
	}
}
