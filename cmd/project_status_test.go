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

// With a path, status counts the locked scripts of each folder, and lists them with --scripts or for one script.
func TestProjectStatusPath(t *testing.T) {
	root := newProject(t)
	writeScript(t, root, "top.sh", "#DEP: star/2.7.11b\nrun\n")
	writeScript(t, root, "src/a.sh", "#DEP: star/2.7.11b\nrun\n")
	writeScript(t, root, "src/plain.sh", "run\n")
	writeScript(t, root, "bad/g.sh", "#DPE: star/2.7.11b\nrun\n")
	writeScript(t, root, "src/qc/b.sh", "#DEP: star/2.7.11b\n#DEP: fastqc/0.12.1\nrun\n")
	writeScript(t, root, "src/qc/c.sh", "#DEP: env.img\nrun\n")
	writeScript(t, root, "src/qc/d.sh", "#DEP: env.img\nrun\n")
	writeScript(t, root, "old/x/e.sh", "#DEP: star/2.7.11b\nrun\n")
	writeScript(t, root, "data/f.sh", "#DEP: star/2.7.11b\nrun\n")
	writeScript(t, root, ".gitignore", "data/\n")
	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(vendorArtifact(t, root, "star/2.7.11b", "echo star\n"))
	if err := lock.Publish(root, l); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "project", "ignore", "old/"); err != nil {
		t.Fatal(err)
	}

	const qc = "src/qc/b.sh  fastqc/0.12.1 not pinned\n" +
		"src/qc/c.sh  env.img is writable\n" +
		"src/qc/d.sh  env.img is writable\n"
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"."}, "FOLDER  SCRIPTS  LOCKED\n./      1        1\nbad/    1        0\nsrc/    4        1\n"},
		{[]string{"src"}, "FOLDER   SCRIPTS  LOCKED\nsrc/     1        1\nsrc/qc/  3        0\n"},
		{[]string{"src/", "--scripts"}, "SCRIPT       STATUS\nsrc/a.sh     locked\n" + qc},
		{[]string{"--scripts", "src/qc"}, "SCRIPT       STATUS\n" + qc},
		{[]string{"src/a.sh"}, "SCRIPT    STATUS\nsrc/a.sh  locked\n"},
	} {
		out, err := run(t, append([]string{"project", "status"}, c.args...)...)
		if err != nil || out != c.want {
			t.Errorf("status %v: err = %v, got:\n%s\nwant:\n%s", c.args, err, out, c.want)
		}
	}

	for path, want := range map[string]string{
		"old/x":        "old/x/ is ignored by project ignore: old/",
		"old/x/e.sh":   "old/x/e.sh is ignored by project ignore: old/",
		"data":         "data/ is ignored by .gitignore: data/",
		"src/plain.sh": "src/plain.sh names no overlay.",
	} {
		if out, err := runConsole(t, "project", "status", path); err != nil || !strings.Contains(out, want) {
			t.Errorf("status %s: err = %v, missing %q in:\n%s", path, err, want, out)
		}
	}

	if out, err := run(t, "project", "status", "--scripts"); err != nil || !strings.Contains(out, "bad/g.sh     line 2: ") || !strings.Contains(out, "top.sh ") {
		t.Errorf("err = %v, scripts of the current directory:\n%s", err, out)
	}

	// Rows are written from the current directory, as the path is.
	t.Chdir(filepath.Join(root, "src"))
	out, err := run(t, "project", "status", ".")
	if want := "FOLDER  SCRIPTS  LOCKED\n./      1        1\nqc/     3        0\n"; err != nil || out != want {
		t.Errorf("err = %v, from src:\n%s\nwant:\n%s", err, out, want)
	}
	if _, err := run(t, "project", "status", t.TempDir()); err == nil {
		t.Error("a folder outside the project was accepted")
	}
}
