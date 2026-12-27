package scheduler

import (
	"testing"
	"time"
)

func TestLsfStates(t *testing.T) {
	const header = "JOBID   USER    STAT  QUEUE      FROM_HOST   EXEC_HOST   JOB_NAME   SUBMIT_TIME\n"
	for name, tc := range map[string]struct {
		body    string
		want    JobState
		wantErr bool
	}{
		"waiting":                 {"echo '" + header + "7  u  PEND  normal  h  -  j  Dec 27 19:13'", JobPending, false},
		"ended with an error":     {"echo '" + header + "7  u  EXIT  normal  h  -  j  Dec 27 19:13'", JobFailed, false},
		"forgotten, exit 0":       {"echo 'Job <7> is not found' >&2", JobNotFound, false},
		"forgotten, exit 255":     {"echo 'Job <7> is not found' >&2; exit 255", JobNotFound, false},
		"another job's not found": {"echo 'Job <77> is not found' >&2; exit 255", JobUnknown, true},
		"LSF is down":             {"echo 'LSF is down. Please wait ...' >&2; exit 255", JobUnknown, true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := StateOf(t.Context(), &lsfClient{bjobsBin: fakeTool(t, tc.body)}, "7")
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Errorf("state = %s, %v, want %s, error %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}

func TestParseLsfQueues(t *testing.T) {
	const out = `
QUEUE: all
  -- No description provided.

DEFAULT LIMITS: RUNLIMIT                
 90.0 min

MAXIMUM LIMITS: CPULIMIT                
 60.0 min of head
 RUNLIMIT                
 240.0 min
 TASKLIMIT               
 1 2 8

 FILELIMIT DATALIMIT STACKLIMIT CORELIMIT MEMLIMIT SWAPLIMIT PROCESSLIMIT THREADLIMIT
  20000 K    19.5 G       2 G    19.5 G     3.9 G    48.8 G       5            9      

SCHEDULING PARAMETERS
---------------------------------------------------------------

QUEUE: one-row
MAXIMUM LIMITS:
 CPULIMIT                RUNLIMIT
 20.0 min of hostA       1440.0 min of hostA

QUEUE: default-only
DEFAULT LIMITS: RUNLIMIT
 10.0 min

QUEUE: free
`
	got := parseLsfQueues(out)
	want := map[string]time.Duration{"all": 4 * time.Hour, "one-row": 24 * time.Hour, "default-only": 0, "free": 0}
	if len(got) != len(want) {
		t.Errorf("read %d queues, want %d", len(got), len(want))
	}
	for name, limit := range want {
		if q := got[name]; q == nil || q.MaxTime != limit || q.MaxMemMBPerNode != 0 || q.MaxCpusPerNode != 0 {
			t.Errorf("%s = %+v, want only a run time of %s", name, q, limit)
		}
	}
}

func TestParseLsfVersion(t *testing.T) {
	for out, want := range map[string]string{
		"IBM Spectrum LSF 10.1.0.0 build 602464, May 13 2025\nCopyright IBM Corp. 1992, 2016.\n\n  binary type: linux3.10": "10.1.0.0",
		"Platform LSF 9.1.3.0, Jul 04 2014\nCopyright":                                                                     "9.1.3.0",
		"something else\nmore": "something else",
	} {
		if got := parseLsfVersion(out); got != want {
			t.Errorf("version = %q, want %q", got, want)
		}
	}
}
