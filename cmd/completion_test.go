package cmd

import (
	"bytes"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"testing"

	"github.com/spf13/cobra"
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

// Each generated script holds the picker, so none of the replacements misses its anchor.
func TestCompletionScriptsHoldThePicker(t *testing.T) {
	for _, tc := range []struct {
		shell    string
		generate func(io.Writer) error
		process  func(string) string
	}{
		{"bash", func(w io.Writer) error { return rootCmd.GenBashCompletionV2(w, true) }, postProcessBashCompletion},
		{"zsh", rootCmd.GenZshCompletion, postProcessZshCompletion},
		{"fish", func(w io.Writer) error { return rootCmd.GenFishCompletion(w, true) }, postProcessFishCompletion},
	} {
		var buf bytes.Buffer
		if err := tc.generate(&buf); err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(tc.process(buf.String()), "Pick an installed overlay in fzf"); n != 1 {
			t.Errorf("the %s script holds %d pickers, want 1", tc.shell, n)
		}
	}
}

// TestBashPicker presses Tab in bash with a fake fzf that picks the last line.
// Only completions marked as installed names, more than one of them, open it.
func TestBashPicker(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not found")
	}
	var buf bytes.Buffer
	if err := rootCmd.GenBashCompletionV2(&buf, true); err != nil {
		t.Fatal(err)
	}
	marked := cobra.ShellCompDirectiveNoFileComp | directivePicker
	for _, tc := range []struct {
		name      string
		offered   string
		directive cobra.ShellCompDirective
		want      string
	}{
		{"installed names", "star/1 star/2", marked, "star/2"},
		{"one installed name", "star/1", marked, "star/1"},
		{"values of a flag", "all conda", cobra.ShellCompDirectiveNoFileComp, "all conda"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := postProcessBashCompletion(buf.String()) + fmt.Sprintf(`
condatainer() { printf '%%s\n' %s :%d; }
fzf() { tail -n 1; }
COMP_WORDS=(condatainer remove "")
COMP_CWORD=2
COMP_LINE="condatainer remove "
COMP_POINT=${#COMP_LINE}
COMP_TYPE=9
__start_condatainer 2>/dev/null
echo "${COMPREPLY[*]}"
`, tc.offered, tc.directive)
			out, err := exec.Command(bash, "--norc", "-c", script).Output()
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(strings.Fields(string(out)), " "); got != tc.want {
				t.Errorf("completions = %q, want %q", got, tc.want)
			}
		})
	}
}
