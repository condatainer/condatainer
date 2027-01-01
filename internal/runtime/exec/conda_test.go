package exec

import (
	"bytes"
	"context"
	"slices"
	"testing"

	"github.com/condatainer/condatainer/internal/utils"
)

func TestInitCondaEnvSkipsEmptyPackageList(t *testing.T) {
	err := InitCondaEnv(context.Background(), "/path/that/does/not/exist.img", "", nil, nil, false, IO{})
	if err != nil {
		t.Fatalf("empty initialization returned %v", err)
	}
}

func TestCondaScratchOverlaysAppendsSnapshotOnlyWhenGiven(t *testing.T) {
	if got := condaScratchOverlays("/tmp/x.img", ""); !slices.Equal(got, []string{"/tmp/x.img"}) {
		t.Fatalf("overlays = %v, want just the img", got)
	}
	want := []string{"/tmp/x.img", "/proj/env.sqf"}
	if got := condaScratchOverlays("/tmp/x.img", "/proj/env.sqf"); !slices.Equal(got, want) {
		t.Fatalf("overlays = %v, want %v", got, want)
	}
}

func TestQuietIOKeepsErrors(t *testing.T) {
	defer func(old bool) { utils.QuietMode = old }(utils.QuietMode)
	var out, errs bytes.Buffer
	for _, quiet := range []bool{false, true} {
		utils.QuietMode = quiet
		got := quietIO(IO{Stdout: &out, Stderr: &errs})
		if (got.Stdout == nil) != quiet || got.Stderr != &errs {
			t.Errorf("quiet %v: stdout kept = %v, stderr kept = %v", quiet, got.Stdout != nil, got.Stderr == &errs)
		}
	}
}
