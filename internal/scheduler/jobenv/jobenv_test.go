package jobenv

import "testing"

func TestOwner(t *testing.T) {
	cases := map[string]string{
		"MEM_GB":               "CondaTainer",
		"CNT_JOB_NCPU":         "CondaTainer",
		"NRANK":                "",
		"CNT_HELPER_PORT":      "",
		"PATH":                 "",
		"NCPUS":                "",
		"CUDA_VISIBLE_DEVICES": "",
		"SBATCH_ACCOUNT":       "the scheduler",
		"LSB_JOBID":            "the scheduler",
		"OMP_NUM_THREADS":      "",
		"PASSWORD":             "",
	}
	for name, want := range cases {
		if got := Owner(name); got != want {
			t.Errorf("Owner(%q) = %q, want %q", name, got, want)
		}
	}
}
