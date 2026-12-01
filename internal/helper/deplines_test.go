package helper

import (
	"errors"
	"slices"
	"testing"

	"github.com/condatainer/condatainer/internal/utils"
)

func TestDependencyLines(t *testing.T) {
	text := "#!/bin/bash\n#DEP: base\n#DEP: opencode/1 optional=true ## agent\n#DEP: base optional=true\n" +
		"#DEP: codex optional=true\n#DEP: codex\n#DEP: star=2.7.11b optional=false\n"
	lines, err := DependencyLines(utils.ScanAnnotations([]byte(text)), utils.OptionOptional)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := RequiredNames(lines), []string{"base", "codex", "star/2.7.11b"}; !slices.Equal(got, want) {
		t.Errorf("required = %v, want %v: a name is required when any of its lines is", got, want)
	}
	if got, want := OptionalNames(lines), []string{"opencode/1"}; !slices.Equal(got, want) {
		t.Errorf("optional = %v, want %v", got, want)
	}
	if lines[1].Line != 3 {
		t.Errorf("line = %d, want 3", lines[1].Line)
	}
}

func TestDependencyLinesReportsABadOptionAndKeepsTheRest(t *testing.T) {
	lines, err := DependencyLines(utils.ScanAnnotations([]byte("#DEP: base\n#DEP: star colour=red\n")), utils.OptionOptional)
	if !errors.Is(err, utils.ErrHeaderOption) {
		t.Fatalf("err = %v, want utils.ErrHeaderOption", err)
	}
	if got := RequiredNames(lines); !slices.Equal(got, []string{"base"}) {
		t.Errorf("required = %v, want [base]", got)
	}
}
