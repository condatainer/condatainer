package cmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/project/projecttest"
)

// A listing says of each build whether a pin needs it.
func TestProjectStoreList(t *testing.T) {
	root := t.TempDir()
	kept, other := keepBuild(t, root, "kept"), keepBuild(t, root, "other")
	projecttest.PinEnv(t, root, "env.sqf", "kept")
	l, err := lock.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	verified, _ := lock.Verify(root, l)
	builds, issues := project.KeptBuilds(root, l, verified, nil)
	if len(builds) != 2 || len(issues) != 0 {
		t.Fatalf("builds = %v, issues = %v", builds, issues)
	}
	uses := map[string]project.BuildUse{}
	for _, build := range builds {
		uses[build.Path] = build.Use
	}
	if uses[kept] != project.UsePinned || uses[other] != project.UseNone {
		t.Errorf("uses = %v", uses)
	}
	var out bytes.Buffer
	writeKeptBuilds(&out, builds)
	for _, want := range []string{"PINNED", "REGISTRY", "yes", "env@"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("listing lacks %q:\n%s", want, out.String())
		}
	}
}
