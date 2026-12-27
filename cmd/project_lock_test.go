package cmd

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/project/lock"
)

// A declared but needPin request leaves a valid partial lock and a nonzero
// exit: the lock is published, but never reported as complete.
func TestProjectLockPublishesPartiallyAndFails(t *testing.T) {
	root := newProject(t)
	writeScript(t, root, "run.sh", "#DEP: star/2.7.11b\nrun\n")

	out, err := run(t, "project", "lock", "--json")
	if err == nil {
		t.Fatal("project lock succeeded with an needPin request")
	}
	var doc struct {
		SchemaVersion int `json:"schema_version"`
		Requests      []struct {
			Request  string `json:"request"`
			Pinnable bool   `json:"pinnable"`
			Artifact string `json:"artifact"`
		} `json:"requests"`
		Problems []struct{ Message string }
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	if doc.SchemaVersion != 1 || len(doc.Requests) != 1 || doc.Requests[0].Request != "star/2.7.11b" ||
		!doc.Requests[0].Pinnable || doc.Requests[0].Artifact != "" || len(doc.Problems) == 0 {
		t.Errorf("document = %+v, want the unpinned request and why", doc)
	}
	if _, err := os.Stat(lock.FilePath(root)); err != nil {
		t.Fatalf("no lock was published: %v", err)
	}
	loaded, err := lock.Load(root)
	if err != nil {
		t.Fatalf("the published lock does not load: %v", err)
	}
	if len(loaded.Pins) != 0 {
		t.Fatalf("selections = %#v, want none invented", loaded.Pins)
	}
}

// Reconcile drops a selection nothing declares any more. The lock is
// published right after Reconcile, before the base pin is even attempted, so
// this holds independent of whether a root can be derived.
func TestProjectLockDropsAStaleSelection(t *testing.T) {
	root := newProject(t)
	artifact := vendorArtifact(t, root, "star/2.7.11b", "echo star\n")
	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(artifact)
	if err := lock.Publish(root, l); err != nil {
		t.Fatal(err)
	}
	writeScript(t, root, "run.sh", "echo no declarations\n")

	// No base image is installed, so the run still fails deriving the base
	// pin — but that failure is reported alongside whatever Reconcile already
	// published, not instead of it.
	out, err := runConsole(t, "project", "lock")
	if err == nil {
		t.Fatal("project lock succeeded with no base image installed")
	}
	if !strings.Contains(out, "Dropped 1 pin no script declares:") || !strings.Contains(out, "star/2.7.11b@") {
		t.Errorf("the dropped pin is not named:\n%s", out)
	}
	loaded, err := lock.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Pins) != 0 {
		t.Fatalf("a selection nothing declares survived: %#v", loaded.Pins)
	}
	if _, err := os.Stat(filepath.Join(lock.Dir(root), artifact)); !os.IsNotExist(err) {
		t.Errorf("its artifact was not pruned: %v", err)
	}
}

// A command makes no project of a folder, named by --project or not.
func TestAProjectCommandNeedsAProject(t *testing.T) {
	prev := projectDir
	t.Cleanup(func() { projectDir = prev })
	dir := t.TempDir()
	t.Chdir(dir)

	for _, named := range []string{"", dir} {
		projectDir = named
		if _, err := projectRoot(false); !errors.Is(err, lock.ErrNoProject) || !strings.Contains(err.Error(), "project init") {
			t.Errorf("projectRoot with --project %q = %v, want ErrNoProject naming init", named, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, lock.DirName)); !os.IsNotExist(err) {
		t.Error("resolving a root created cnt-lock/")
	}
}

// A base the lock already holds is kept at its identity, whatever default distro this machine has.
// Nothing is installed here, so re-pinning from the distro would fail instead of returning nil.
func TestProjectLockKeepsAnExistingBase(t *testing.T) {
	root := newProject(t)
	base := vendorArtifact(t, root, "ubuntu22/base", "echo base\n")
	l := lock.New()
	l.Pins[lock.BaseKey] = pinOf(base)
	if err := lock.Publish(root, l); err != nil {
		t.Fatal(err)
	}

	pinned, err := lock.DeriveBase(root, l, "ubuntu24", lock.PinOptions{})
	if err != nil || pinned != nil {
		t.Fatalf("DeriveBase = %v, %v; want it to leave the base alone", pinned, err)
	}
	if got := l.Pins[lock.BaseKey]; !reflect.DeepEqual(got, pinOf(base)) {
		t.Errorf("the base changed: %#v", got)
	}
}

// Skipping a script that cannot be read would drop the pins only it declares.
func TestProjectLockRefusesAFileItCannotRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	root := newProject(t)
	writeScript(t, root, "run.sh", "#DEP: star/2.7.11b\nrun\n")
	l := lock.New()
	l.Pins["star/2.7.11b"] = pinOf(vendorArtifact(t, root, "star/2.7.11b", "echo star\n"))
	if err := lock.Publish(root, l); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(root, "run.sh"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "project", "lock"); err == nil || !strings.Contains(err.Error(), "run.sh: permission denied") {
		t.Errorf("err = %v, want the file named", err)
	}
	if after, err := lock.Load(root); err != nil || len(after.Pins) != 1 {
		t.Errorf("pins = %v, %v, want the lock unchanged", after, err)
	}
}
