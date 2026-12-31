package scheduler

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// A resource directive that cannot be read leaves the script unparsed, and SpecErr names the directive.
func TestSpecErrNamesTheDirective(t *testing.T) {
	for _, tc := range []struct {
		scheduler model.SchedulerType
		line      string
		want      string
	}{
		{model.SchedulerSLURM, "#SBATCH --ntasks=x", "--ntasks=x: not a whole number"},
		{model.SchedulerSLURM, "#SBATCH --time=zz", `invalid --time value "zz"`},
		{model.SchedulerSLURM, "#SBATCH --hint=compute_bound", "--hint=compute_bound is not supported"},
		{model.SchedulerLSF, "#BSUB -n x", "-n x: not a whole number"},
		{model.SchedulerPBS, "#PBS -l nodes=2:ppn=4", "-l nodes=2:ppn=4: "},
	} {
		path := filepath.Join(t.TempDir(), "job.sh")
		if err := os.WriteFile(path, []byte("#!/bin/bash\n"+tc.line+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		specs, err := readSpecs(tc.scheduler, path)
		if err != nil {
			t.Fatal(err)
		}
		if !model.IsUnparsed(specs) || specs.SpecErr == nil || !strings.Contains(specs.SpecErr.Error(), tc.want) {
			t.Errorf("%s: SpecErr = %v, want %q", tc.line, specs.SpecErr, tc.want)
		}
	}
}
