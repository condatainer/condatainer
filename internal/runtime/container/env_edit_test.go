package container

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact/meta"
)

func TestReplaceEnvFile(t *testing.T) {
	img := filepath.Join(t.TempDir(), "env.img")
	read := func() string {
		text, err := os.ReadFile(img + ".env")
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return string(text)
	}
	const first = "# mine\nA=1   ## note\nunset B\n"
	if err := ReplaceEnvFile(img, "", "# mine\r\nA=1   ## note\r\nunset B"); err != nil || read() != first {
		t.Fatalf("a new file = %q, %v, want %q", read(), err, first)
	}
	for name, text := range map[string]string{"no variable": "A=1\nnot a line\n", "PATH": "A=1\nPATH = /x\n", "set and unset": "A=1\nunset A\n"} {
		err := ReplaceEnvFile(img, first, text)
		if !errors.Is(err, ErrEnvLine) || !strings.Contains(err.Error(), ".env:2: ") || read() != first {
			t.Errorf("%s: err = %v, file = %q, want an ErrEnvLine for line 2 and no change", name, err, read())
		}
	}
	if err := ReplaceEnvFile(img, "A=0\n", "A=2\n"); !errors.Is(err, ErrEnvChanged) || read() != first {
		t.Errorf("another text on disk: err = %v, file = %q, want ErrEnvChanged and no change", err, read())
	}
	if err := ReplaceEnvFile(img, first, ""); err != nil || read() != "" {
		t.Errorf("an empty text: err = %v, file = %q", err, read())
	}
}

// The check of a planned text writes nothing, and a helper's variable that the text decides is not added.
func TestPlanEnvFile(t *testing.T) {
	img := filepath.Join(t.TempDir(), "env.img")
	helper := []meta.EnvVar{{Key: "H1", Value: "1"}, {Key: "H2", Value: "2"}, {Key: "H3", Value: "3"}}
	sidecar, sets, add, err := PlanEnvFile(img, "OLD=1\n", "OLD=1\nNEW=2\nH1=mine\nunset H2", helper)
	if want := []meta.EnvVar{{Key: "NEW", Value: "2"}, {Key: "H1", Value: "mine"}}; err != nil || !slices.Equal(sets, want) || !slices.Equal(add, helper[2:]) {
		t.Errorf("sets = %v, add = %v, %v, want %v and H3", sets, add, err, want)
	}
	if len(sidecar.Vars) != 3 || !slices.Equal(sidecar.Unset, []string{"H2"}) {
		t.Errorf("sidecar = %+v, want the three variables and H2 unset", sidecar)
	}
	if _, _, _, err := PlanEnvFile(img, "", "oops\n", nil); !errors.Is(err, ErrEnvLine) {
		t.Errorf("a bad line: %v, want ErrEnvLine", err)
	}
	if _, err := os.Lstat(img + ".env"); !os.IsNotExist(err) {
		t.Errorf("the check wrote a file: %v", err)
	}
}
