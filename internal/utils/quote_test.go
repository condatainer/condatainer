package utils

import (
	"os/exec"
	"strings"
	"testing"
)

// A shell reads each rendered word back as the value, whatever it holds.
func TestShellWordsReachAProgramUnchanged(t *testing.T) {
	values := []string{
		"plain/path-1.0", "", "two words", "a;b", "a&b", "x>y", "(v2)", "it's",
		"$HOME", "$(echo ran)", "`echo ran`", "*", "~", "#c", "a\\b", "line\nbreak",
	}
	out, err := exec.Command("bash", "-c", "printf '%s\\0' "+ShellWords(values)).Output()
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if strings.Join(got, "\x00") != strings.Join(values, "\x00") {
		t.Errorf("the shell read %q, want %q", got, values)
	}
	if ShellWord("plain/path-1.0") != "plain/path-1.0" {
		t.Errorf("a plain word was quoted: %s", ShellWord("plain/path-1.0"))
	}
}
