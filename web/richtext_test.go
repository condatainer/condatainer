package web

import (
	"os/exec"
	"testing"
)

// The message text parts are JavaScript. node runs their test, and the test
// skips when node is not found.
func TestRichtextJS(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not found")
	}
	out, err := exec.Command(node, "--test", "test/").CombinedOutput()
	if err != nil {
		t.Fatalf("node --test failed: %v\n%s", err, out)
	}
}
