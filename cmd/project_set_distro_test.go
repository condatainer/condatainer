package cmd

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/utils"
)

func TestConfirmDistroChange(t *testing.T) {
	old := utils.YesMode
	t.Cleanup(func() { utils.YesMode = old })
	ask := func(from, to string) error {
		return confirmDistroChange(context.Background(), io.Discard, from, to)
	}

	utils.YesMode = false
	if err := ask("", "ubuntu22"); err != nil {
		t.Errorf("a project with no base was asked: %v", err)
	}
	if err := ask("ubuntu22", "ubuntu22"); err != nil {
		t.Errorf("the same distro was asked: %v", err)
	}
	if err := ask("ubuntu24", "ubuntu22"); !errors.Is(err, errDistroChangeDeclined) {
		t.Errorf("a change was accepted with no answer: %v", err)
	}
	utils.YesMode = true
	if err := ask("ubuntu24", "ubuntu22"); err != nil {
		t.Errorf("--yes was refused: %v", err)
	}
}

func TestParseDistroArgs(t *testing.T) {
	for _, tc := range []struct {
		args             []string
		distro, identity string
		bad              bool
	}{
		{args: nil},
		{args: []string{"ubuntu22"}, distro: "ubuntu22"},
		{args: []string{"ubuntu22@b4f7d6e"}, distro: "ubuntu22", identity: "b4f7d6e"},
		{args: []string{"ubuntu22@payload-tree-v1@sha256:b4f7"}, distro: "ubuntu22", identity: "payload-tree-v1@sha256:b4f7"},
		{args: []string{"ubuntu22/base@b4f7d6e"}, distro: "ubuntu22", identity: "b4f7d6e"},
		{args: []string{"ubuntu22/base"}, distro: "ubuntu22"},
		{args: []string{"ubuntu22", "b4f7d6e"}, distro: "ubuntu22", identity: "b4f7d6e"},
		{args: []string{"ubuntu22@", "b4f7d6e"}, bad: true},
		{args: []string{"ubuntu22@b4f7d6e", "b4f7d6e"}, bad: true},
		{args: []string{"@b4f7d6e"}, bad: true},
	} {
		distro, identity, err := parseDistroArgs(tc.args)
		if (err != nil) != tc.bad || distro != tc.distro || identity != tc.identity {
			t.Errorf("%v: got %q, %q, %v", tc.args, distro, identity, err)
		}
	}
}

// A distro that is not installed is refused before the change is asked about.
func TestProjectSetDistroChecksBeforeItAsks(t *testing.T) {
	root := newProject(t)
	l := lock.New()
	l.Pins[lock.BaseKey] = pinOf(vendorArtifact(t, root, "ubuntu24/base", "echo base\n"))
	if err := lock.Publish(root, l); err != nil {
		t.Fatal(err)
	}
	out, err := runConsole(t, "project", "set-distro", "ubuntu22")
	if err == nil || !strings.Contains(err.Error(), "ubuntu22/base is not installed") {
		t.Errorf("err = %v", err)
	}
	if strings.Contains(out, "Changing the base") {
		t.Errorf("the change was asked about:\n%s", out)
	}
}

// The base cannot move away from a distro that another pin names.
func TestProjectSetDistroKeepsThePinnedDistro(t *testing.T) {
	root := newProject(t)
	l := lock.New()
	l.Pins[lock.BaseKey] = pinOf(vendorArtifact(t, root, "ubuntu24/base", "echo base\n"))
	l.Pins["ubuntu24/r/4.4.3"] = pinOf(vendorArtifact(t, root, "ubuntu24/r/4.4.3", "echo r\n"))
	l.Pins["salmon/2.7.0"] = pinOf(vendorArtifact(t, root, "salmon/2.7.0", "echo salmon\n"))
	if err := lock.Publish(root, l); err != nil {
		t.Fatal(err)
	}
	_, err := run(t, "project", "set-distro", "ubuntu22")
	if !errors.Is(err, errDistroPinned) || !strings.Contains(err.Error(), "\n  ubuntu24/r/4.4.3") || strings.Contains(err.Error(), "salmon") {
		t.Errorf("err = %v", err)
	}
	if err := checkDistroPins(l, "ubuntu24", "ubuntu24"); err != nil {
		t.Errorf("another build of the same distro was refused: %v", err)
	}
	delete(l.Pins, "ubuntu24/r/4.4.3")
	if err := checkDistroPins(l, "ubuntu24", "ubuntu22"); err != nil {
		t.Errorf("a project with only apps was refused: %v", err)
	}
}
