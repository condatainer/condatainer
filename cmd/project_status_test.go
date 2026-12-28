package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/helper/helperhistory"
	"github.com/condatainer/condatainer/internal/project/lock"
)

// A mistyped header loses its dependency, so status shows the header and the pin nothing declares.
func TestProjectStatusWarnsOfWhatValidateFailsOn(t *testing.T) {
	root := newProject(t)
	writeScript(t, root, "run.sh", "#DEP: star/2.7.11b\nrun\n")
	l := lock.New()
	l.Pins[lock.BaseKey] = pinOf(vendorArtifact(t, root, "ubuntu24/base", "echo base\n"))
	l.Pins["star/2.7.11b"] = pinOf(vendorArtifact(t, root, "star/2.7.11b", "echo star\n"))
	if err := lock.Publish(root, l); err != nil {
		t.Fatal(err)
	}
	const fine = "Every dependency is pinned."
	out, err := runConsole(t, "project", "status")
	if err != nil || !strings.Contains(out, "2 pins. "+fine) {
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

func TestProjectStatusWarnsOfAMissingBase(t *testing.T) {
	newProject(t)
	out, err := runConsole(t, "project", "status")
	if err != nil || !strings.Contains(out, noBase) || strings.Contains(out, "Every dependency") {
		t.Errorf("err = %v, status with no base:\n%s", err, out)
	}
}

func TestProjectStatusWarnsOfDamagedRecords(t *testing.T) {
	root := newProject(t)
	writeScript(t, root, "run.sh", "#DEP: star/2.7.11b\nrun\n")
	artifact := vendorArtifact(t, root, "star/2.7.11b", "echo star\n")
	l := lock.New()
	l.Pins[lock.BaseKey] = pinOf(vendorArtifact(t, root, "ubuntu24/base", "echo base\n"))
	l.Pins["star/2.7.11b"] = pinOf(artifact)
	if err := lock.Publish(root, l); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(lock.Dir(root), artifact)); err != nil {
		t.Fatal(err)
	}
	out, err := runConsole(t, "project", "status")
	if err != nil || !strings.Contains(out, artifact) || strings.Contains(out, "Every dependency") {
		t.Errorf("err = %v, status over damaged records:\n%s", err, out)
	}
}

// Status counts the overlays helpers used that are not pinned, and --helpers lists every one of them.
func TestProjectStatusHelpers(t *testing.T) {
	root := newProject(t)
	for _, name := range []string{"env.img", "ref.sqf"} {
		if err := os.WriteFile(filepath.Join(root, name), nil, 0o664); err != nil {
			t.Fatal(err)
		}
	}
	if err := helperhistory.RecordUsed(root, "jupyterlab", ".", nil, []string{"ref.sqf"}, nil); err != nil {
		t.Fatal(err)
	}
	out, err := runConsole(t, "project", "status")
	if err != nil || !strings.Contains(out, "2 overlays used by helpers are not pinned") || strings.Contains(out, "ref.sqf") {
		t.Errorf("err = %v, status:\n%s", err, out)
	}

	listed, err := run(t, "project", "status", "--helpers")
	want := "OVERLAY  USED BY     PINNED\nenv.img  jupyterlab  no, freeze it first\nref.sqf  jupyterlab  no\n"
	if err != nil || listed != want {
		t.Errorf("err = %v, got:\n%s\nwant:\n%s", err, listed, want)
	}
}
