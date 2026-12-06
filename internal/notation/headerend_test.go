package notation

import "testing"

func TestHeaderEnd(t *testing.T) {
	for _, tc := range []struct {
		name  string
		lines []string
		want  int
	}{
		{"the shebang and comments are the block", []string{"#!/bin/bash", "#DEP: a", "", "# note", "echo hi", "#DEP: b"}, 4},
		{"a script of comments is all block", []string{"#!/bin/bash", "#DEP: a"}, 2},
		{"code first leaves no block", []string{"echo hi", "#DEP: a"}, 0},
		{"an indented comment still counts", []string{"  # note", "ls"}, 1},
		{"no lines", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := HeaderEnd(tc.lines); got != tc.want {
				t.Errorf("HeaderEnd = %d, want %d", got, tc.want)
			}
		})
	}
}
