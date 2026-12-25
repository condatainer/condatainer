package cmd

import (
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/project/lock"
)

// A mistyped header loses its dependency, so status shows the header and the pin nothing declares.
func TestProjectStatusWarnsOfWhatValidateFailsOn(t *testing.T) {
	root := newProject(t)
	writeScript(t, root, "run.sh", "#DEP: star/2.7.11b\nrun\n")
	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(vendorArtifact(t, root, "star/2.7.11b", "echo star\n"))
	if err := lock.Publish(root, l); err != nil {
		t.Fatal(err)
	}
	const fine = "Every dependency is pinned."
	out, err := runConsole(t, "project", "status")
	if err != nil || !strings.Contains(out, "1 pin. "+fine) {
		t.Errorf("err = %v, status of a pinned project:\n%s", err, out)
	}

	writeScript(t, root, "run.sh", "#DPE: star/2.7.11b\nrun\n")
	out, err = runConsole(t, "project", "status")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"1 pin no script declares:", "  star/2.7.11b", "run.sh:", "#DPE:"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, fine) {
		t.Errorf("status says nothing is wrong:\n%s", out)
	}
}
