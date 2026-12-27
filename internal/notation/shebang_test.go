package notation

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestShebangCommand(t *testing.T) {
	for script, want := range map[string][2]string{
		"#!/bin/bash\n":                         {"/bin/bash", ""},
		"#!/bin/bash -ex\necho\n":               {"/bin/bash", "-ex"},
		"#!/usr/bin/env python3\r\n":            {"/usr/bin/env", "python3"},
		"#!/usr/bin/env -S Rscript --vanilla\n": {"/usr/bin/env", "-S Rscript --vanilla"},
	} {
		interpreter, argument, err := ShebangCommand([]byte(script))
		if err != nil || interpreter != want[0] || argument != want[1] {
			t.Errorf("%q: %q %q %v, want %q", script, interpreter, argument, err, want)
		}
	}
	if _, _, err := ShebangCommand([]byte("#!/bin/sh\n")); !errors.Is(err, ErrShebang) {
		t.Errorf("an unsupported line: %v", err)
	}
}

func TestCheckShebang(t *testing.T) {
	for _, ok := range []string{
		"#!/bin/bash\necho hi\n", "#!/usr/bin/bash -e\n", "#!/usr/bin/env python3\n", "#!/bin/env bash\r\n", "#!/usr/bin/env -S python3 -u\n",
	} {
		if err := CheckShebang([]byte(ok)); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"", "echo hi\n", "#!/bin/sh\n", "#!/usr/bin/python3\n", "#!/usr/bin/env\n", "#!/usr/bin/env -S\n", "#!/usr/bin/env -i bash\n", "#!\n",
	} {
		if err := CheckShebang([]byte(bad)); !errors.Is(err, ErrShebang) {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// A line with two words after the program cannot run, and the file is still a script.
func TestShebangOfTwoWords(t *testing.T) {
	for text, tc := range map[string]struct {
		want   string
		script bool
	}{
		"#!/bin/bash -e -x\n":                {`first line can have only one option after /bin/bash, not "-e -x"`, true},
		"#!/usr/bin/env Rscript --vanilla\n": {`first line can have only the program name after /usr/bin/env; write "/usr/bin/env -S Rscript --vanilla"`, true},
		"#!/bin/sh -e -x\n":                  {ErrShebang.Error(), false},
	} {
		if err := CheckShebang([]byte(text)); err == nil || err.Error() != tc.want {
			t.Errorf("%q: %v, want %s", text, err, tc.want)
		}
		file := filepath.Join(t.TempDir(), "x")
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		if got, err := IsScriptFile(file); err != nil || got != tc.script {
			t.Errorf("%q is a script: %v, %v; want %v", text, got, err, tc.script)
		}
	}
	if _, err := IsScriptFile(filepath.Join(t.TempDir(), "none")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a missing file: %v", err)
	}
}
