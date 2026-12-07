package recipe

import (
	"errors"
	"strings"
	"testing"
)

// #ENV: is a declaration: the variable, value= and an optional desc=. A value with blanks is quoted.
func TestParseReadsEnv(t *testing.T) {
	r := parse(t, "recipes/tool-template", "#!/bin/bash\n#TARGET: tool/{{v}}\n#PH: v values=1.0\n"+
		"#ENV: TOOL_HOME value={prefix}/share desc='tool {{v}} data'\n#ENV: TOOL_MSG value='hello world'\necho build\n")
	if len(r.Env) != 2 || r.Env[0].Key != "TOOL_HOME" || r.Env[0].Value(nil) != "{prefix}/share" || r.Env[0].Note != "tool {{v}} data" {
		t.Fatalf("Env = %+v", r.Env)
	}
	if r.Env[1].Value(nil) != "hello world" || r.Env[1].Note != "" {
		t.Errorf("Env[1] = %+v, want the quoted value and no description", r.Env[1])
	}
	for text, want := range map[string]string{
		"#ENV: TOOL_HOME={prefix}\n":                         "not a variable name",
		"#ENV: 1TOOL value=x\n":                              "not a variable name",
		"#ENV: TOOL_HOME desc=x\n":                           "value= is required",
		"#ENV: PATH value={prefix}/extra\n":                  "PATH cannot be set",
		"#ENV: TOOL_HOME value=a\n#ENV: TOOL_HOME value=b\n": "set on line 2 too",
		"#ENV: TOOL_HOME value=a note=b\n":                   "note",
	} {
		_, err := Parse("recipes/tool/1.0", strings.NewReader("#!/bin/bash\n"+text))
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want ErrInvalid containing %q", text, err, want)
		}
	}
}
