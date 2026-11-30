package notation

import (
	"strings"
	"testing"
)

// A broken continuation names the line that cannot continue it, or says nothing follows.
func TestContinuationMessage(t *testing.T) {
	for text, want := range map[string]string{
		"#X: a \\\necho hi\n": "line 2 is not a comment line",
		"#X: a \\\n#Y: b\n":   "line 2 is a header of its own",
		"#X: a \\\n":          "nothing follows it",
		"#X: a \\":            "nothing follows it",
	} {
		if err := Scan([]byte(text))[0].Err; err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Scan(%q) Err = %v, want it to contain %q", text, err, want)
		}
	}
}

func TestStray(t *testing.T) {
	text := []byte("#!/bin/bash\n#DEP: a/1\nset -e\n#DEP: b/2\n#TODO: later\n")
	got := Stray(text, "#DEP")
	if len(got) != 1 || got[0].Value != "b/2" || got[0].Line != 4 {
		t.Errorf("Stray = %#v", got)
	}
	if all := Stray(text); len(all) != 2 {
		t.Errorf("without keys, Stray = %#v, want both", all)
	}
}
