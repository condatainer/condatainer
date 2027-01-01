package conda

import (
	"errors"
	"strings"
	"testing"
)

func TestCheckPip(t *testing.T) {
	for _, tc := range []struct {
		entry string
		want  error
		say   string
	}{
		{"cowsay==6.1", nil, ""},
		{"tool[x]>=1,<2 ; python_version > '3'", nil, ""},
		{"https://lab.org/tool-1.0.whl", nil, ""},
		{"tool @ https://lab.org/tool-1.0.whl#sha256=ab", nil, ""},
		{"git+https://github.com/lab/tool@v1", nil, ""},
		{"git+ssh://git@github.com/lab/tool", nil, ""},
		{"--extra-index-url https://lab.org/simple", nil, ""},
		{"-r https://lab.org/requirements.txt", nil, ""},
		{"-r requirements.txt", ErrPipLocal, "list its packages"},
		{"--requirement=reqs/all.txt", ErrPipLocal, "list its packages"},
		{"-e .", ErrPipLocal, "overlay freeze"},
		{"-e tool", ErrPipLocal, "overlay freeze"},
		{"-e git+https://github.com/lab/tool", ErrPipEditable, "remove the -e"},
		{".", ErrPipLocal, "overlay freeze"},
		{".[dev]", ErrPipLocal, "overlay freeze"},
		{"../tool", ErrPipLocal, "overlay freeze"},
		{"/home/me/tool", ErrPipLocal, "overlay freeze"},
		{"tool-1.0-py3-none-any.whl", ErrPipLocal, "overlay freeze"},
		{"tool @ file:///home/me/tool", ErrPipLocal, "overlay freeze"},
		{"git+file:///home/me/tool", ErrPipLocal, "overlay freeze"},
	} {
		err := CheckPip([]byte("dependencies:\n  - pip\n  - pip:\n    - cowsay\n    - \"" + tc.entry + "\"\n"))
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: error = %v, want %v", tc.entry, err, tc.want)
		}
		if err != nil && !strings.Contains(err.Error(), tc.say) {
			t.Errorf("%s: error = %v, want it to say %q", tc.entry, err, tc.say)
		}
	}
	if err := CheckPip([]byte("@CONDATAINER-EXPLICIT\npip tool @ file:///home/me/tool.whl\n")); !errors.Is(err, ErrPipLocal) {
		t.Errorf("a list with a local path: error = %v", err)
	}
}
