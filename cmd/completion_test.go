package cmd

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"
)

// TestBashCompletionDoubleDash presses Tab in bash against a stub condatainer that always offers two flags.
func TestBashCompletionDoubleDash(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not found")
	}
	var buf bytes.Buffer
	if err := rootCmd.GenBashCompletionV2(&buf, true); err != nil {
		t.Fatal(err)
	}
	script := postProcessBashCompletion(buf.String()) + `
condatainer() { printf '%s\n' --debug --quiet :4; }
COMP_WORDS=("$@")
COMP_CWORD=$(($# - 1))
COMP_LINE="$*"
COMP_POINT=${#COMP_LINE}
COMP_TYPE=9
__start_condatainer 2>/dev/null
echo "${COMPREPLY[*]}"
`
	tests := []struct {
		line string
		want string
	}{
		{"condatainer --", "--debug --quiet"},
		{"condatainer exec --", "--debug --quiet"},
		{"condatainer exec --d", "--debug"},
		{"condatainer exec -- l", ""},
		{"condatainer exec -- --", ""},
	}
	for _, tt := range tests {
		t.Run(tt.line, func(t *testing.T) {
			args := append([]string{"--norc", "-c", script, "bash"}, strings.Fields(tt.line)...)
			out, err := exec.Command(bash, args...).Output()
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(strings.Fields(string(out)), " "); got != tt.want {
				t.Errorf("completions = %q, want %q", got, tt.want)
			}
		})
	}
}
