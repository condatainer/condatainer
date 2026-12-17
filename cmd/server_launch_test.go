package cmd

import "testing"

func TestServerLaunchTakesOneDirectory(t *testing.T) {
	for _, args := range [][]string{nil, {"a", "b"}} {
		if err := serverLaunchCmd.Args(serverLaunchCmd, args); err == nil {
			t.Errorf("server launch accepted %d arguments", len(args))
		}
	}
	if err := serverLaunchCmd.Args(serverLaunchCmd, []string{"/run/condatainer"}); err != nil {
		t.Errorf("server launch refused a directory: %v", err)
	}
}
