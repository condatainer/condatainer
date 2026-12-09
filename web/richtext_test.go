package web

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// The message text parts are JavaScript. node runs their test, and the test
// skips when node is not found.
func TestRichtextJS(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not found")
	}
	// The files are named, since not every node version takes a directory.
	files, err := filepath.Glob("test/*.test.js")
	if err != nil || len(files) == 0 {
		t.Fatalf("no JavaScript test found: %v", err)
	}
	out, err := exec.Command(node, append([]string{"--test"}, files...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("node --test failed: %v\n%s", err, out)
	}
}
