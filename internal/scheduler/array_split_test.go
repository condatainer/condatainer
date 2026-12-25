package scheduler

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The job script gives a task the arguments SplitArrayLine counts, and expands nothing in them.
func TestArrayBlockSplitsAsSplitArrayLine(t *testing.T) {
	for line, want := range map[string][]string{
		`sample1 condition_A`:      {"sample1", "condition_A"},
		`sample2 "b c"  'd  e'`:    {"sample2", "b c", "d  e"},
		"a\tb":                     {"a", "b"},
		`it"'"s 'say "hi"' x"y z"`: {"it's", `say "hi"`, "xy z"},
		`* $HOME $(echo no) \n`:    {"*", "$HOME", "$(echo", "no)", `\n`},
		"é \"ü ö\"":                {"é", "ü ö"},
	} {
		if got := SplitArrayLine(line); !slices.Equal(got, want) {
			t.Errorf("SplitArrayLine(%q) = %q, want %q", line, got, want)
		}
		for _, end := range []string{"\n", "\r\n"} {
			dir := t.TempDir()
			input := filepath.Join(dir, "samples.txt")
			if err := os.WriteFile(input, []byte("first"+end+line+end), 0o644); err != nil {
				t.Fatal(err)
			}
			var script bytes.Buffer
			writeArrayBlock(&script, "2", input, dir, "job", 2, false)
			script.WriteString("printf '%s\\n' " + ArrayArgs + "\n")
			cmd := exec.Command("bash", "-c", script.String())
			cmd.Dir = dir
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%q: %v: %s", line, err, out)
			}
			logs, _ := filepath.Glob(filepath.Join(dir, "job_2_*.log"))
			if len(logs) != 1 {
				t.Fatalf("%q: logs = %q, want one", line, logs)
			}
			out, err := os.ReadFile(logs[0])
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n"); !slices.Equal(got, want) {
				t.Errorf("job arguments of %q = %q, want %q", line, got, want)
			}
		}
	}
}
