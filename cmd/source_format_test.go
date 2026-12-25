package cmd

import (
	"os"
	"strings"
	"testing"
)

const unformatted = "#!/bin/bash\n#TARGET: tool/1.0\n#DESC: A tool\nmkdir \"$CNT_BUILD_PREFIX\"\n"

func resetSourceFormat() { sourceFormatKind, sourceFormatCheck = "", false }

// --check lists the file and fails without writing. Without it the file is written, and a second run is clean.
func TestSourceFormat(t *testing.T) {
	sourceTree(t, unformatted)
	resetSourceFormat()
	out, err := run(t, "source", "format", "--check", ".")
	if err == nil || !strings.Contains(err.Error(), "1 of 1 file(s) need formatting") || out != "recipes/tool/1.0\n" {
		t.Errorf("out = %q, err = %v", out, err)
	}
	if data, _ := os.ReadFile("recipes/tool/1.0"); string(data) != unformatted {
		t.Error("--check wrote the file")
	}
	resetSourceFormat()
	if out, err = run(t, "source", "format", "."); err != nil || out != "recipes/tool/1.0\n" {
		t.Errorf("out = %q, err = %v", out, err)
	}
	if data, _ := os.ReadFile("recipes/tool/1.0"); !strings.HasPrefix(string(data), "#!/bin/bash\n#DESC: A tool\n#TARGET: tool/1.0\n\nmkdir") {
		t.Errorf("file:\n%s", data)
	}
	resetSourceFormat()
	if out, err = run(t, "source", "format", "--check", "."); err != nil || out != "" {
		t.Errorf("second run: out = %q, err = %v", out, err)
	}
}

// A file outside recipes/ and helpers/ is refused, and the refusal names the kinds format takes.
func TestSourceFormatNamesItsKinds(t *testing.T) {
	sourceTree(t, unformatted)
	resetSourceFormat()
	if err := os.WriteFile("x.sh", []byte(unformatted), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "source", "format", "x.sh"); err == nil || !strings.Contains(err.Error(), "--kind build or helper") {
		t.Errorf("err = %v", err)
	}
	resetSourceFormat()
	if _, err := run(t, "source", "format", "--kind", "run", "x.sh"); err == nil || !strings.Contains(err.Error(), "use build or helper") {
		t.Errorf("--kind run: err = %v", err)
	}
}

// A header that cannot be read is a warning that names the file. The command still succeeds.
func TestSourceFormatWarnsOfAnUnreadableHeader(t *testing.T) {
	sourceTree(t, "#!/bin/bash\n#NCPU: 2\n#DESC: A \\\necho hi\n")
	resetSourceFormat()
	out, err := run(t, "source", "format", "--check", ".")
	if err != nil || out != "recipes/tool/1.0: warning: the header cannot be read\n" {
		t.Errorf("out = %q, err = %v", out, err)
	}
}
