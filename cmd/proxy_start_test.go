package cmd

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/condatainer/condatainer/internal/runtime/hostrun"
)

// Inside a container the start runs on the node of the container, with the flags that were typed.
func TestProxyStartInAContainerRunsOnItsNode(t *testing.T) {
	var sent hostrun.Call
	answer := error(nil)
	oldInside, oldCall := runInsideContainer, hostRunCall
	runInsideContainer = func() bool { return true }
	hostRunCall = func(_ context.Context, call hostrun.Call) (int, error) { sent = call; return 0, answer }
	t.Cleanup(func() {
		runInsideContainer, hostRunCall = oldInside, oldCall
		fl := proxyStartCmd.Flags().Lookup("port")
		fl.Value.Set("0") //nolint:errcheck
		fl.Changed = false
	})
	proxyStartCmd.SetContext(context.Background())
	if err := proxyStartCmd.ParseFlags([]string{"-p", "4000"}); err != nil {
		t.Fatal(err)
	}
	if err := runProxyStart(proxyStartCmd, nil); err != nil {
		t.Fatal(err)
	}
	if want := []string{"condatainer", "proxy", "start", "--port=4000"}; !slices.Equal(sent.Argv, want) || sent.On != hostrun.OnLocalhost {
		t.Errorf("sent %q on %q, want %q on localhost", sent.Argv, sent.On, want)
	}
	answer = hostrun.ErrNoRelay
	if err := runProxyStart(proxyStartCmd, nil); !errors.Is(err, hostrun.ErrNoRelay) {
		t.Errorf("start with no relay = %v, want ErrNoRelay", err)
	}
}
