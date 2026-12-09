package notation

import "testing"

// Apply writes the one word, and keeps the layout, the note, the line endings and every other line.
func TestApply(t *testing.T) {
	for name, tc := range map[string]struct {
		in, want string
		rewrites []Rewrite
	}{
		"replace": {
			"#!/bin/bash\n#PH: v   sort=down values=2,1  ## note\necho\n",
			"#!/bin/bash\n#PH: v   sort=down values=3,2,1  ## note\necho\n",
			[]Rewrite{{Line: 2, Option: "values", Value: "3,2,1"}},
		},
		"wrapped, with two changes": {
			"#SLOT: r desc='R version' \\\r\n#      default=r/1 sort=down choices=r/1\r\necho\r\n",
			"#SLOT: r desc='R version' \\\r\n#      default=r/2 sort=down choices=r/2,r/1\r\necho\r\n",
			[]Rewrite{{Line: 1, Option: "default", Value: "r/2"}, {Line: 1, Option: "choices", Value: "r/2,r/1"}},
		},
		"a list broken across lines is joined": {
			"#PH: v sort=down values=3,\\\n#  2,\\\n#  1\n#DESC: x\n",
			"#PH: v sort=down values=4,3,2,1\n#DESC: x\n",
			[]Rewrite{{Line: 1, Option: "values", Value: "4,3,2,1"}},
		},
		"added before an option that wraps": {
			"#SLOT: r desc='R' \\\n#      sort=down choices=r/1\n",
			"#SLOT: r desc='R' default=r/1 \\\n#      sort=down choices=r/1\n",
			[]Rewrite{{Line: 1, Option: "default", Value: "r/1", Before: "sort"}},
		},
		"added after an option": {
			"#DEP: samtools/1 min=1.10 type=app ## x\n",
			"#DEP: samtools/1 min=1.10 max=1.22 type=app ## x\n",
			[]Rewrite{{Line: 1, Option: "max", Value: "1.22", After: "min"}},
		},
		"added last": {
			"#DEP: samtools/1\n",
			"#DEP: samtools/1 max=1.22\n",
			[]Rewrite{{Line: 1, Option: "max", Value: "1.22", After: "min"}},
		},
		"the first word": {
			"#DEP: samtools/1.20 min=1.10\n",
			"#DEP: samtools/1.22 min=1.10\n",
			[]Rewrite{{Line: 1, Value: "samtools/1.22"}},
		},
	} {
		got, err := Apply([]byte(tc.in), tc.rewrites)
		if err != nil || string(got) != tc.want {
			t.Errorf("%s: err = %v, got %q, want %q", name, err, got, tc.want)
		}
	}
	if _, err := Apply([]byte("#DEP: a\necho\n"), []Rewrite{{Line: 2, Option: "max", Value: "1"}}); err == nil {
		t.Error("a line with no header was rewritten")
	}
	text := []byte("#PH: v values=2,1 sort=down\n")
	if got, ok := Word(text, 1, "values"); !ok || got != "2,1" {
		t.Errorf("Word = %q, %v", got, ok)
	}
	if got, ok := Word(text, 1, ""); !ok || got != "v" {
		t.Errorf("first word = %q, %v", got, ok)
	}
	if _, ok := Word(text, 1, "default"); ok {
		t.Error("Word found an option the line lacks")
	}
}
