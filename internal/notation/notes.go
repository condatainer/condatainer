package notation

import "github.com/condatainer/condatainer/internal/utils"

// Notes is what a reader warns of in one file that it reads all the same.
type Notes struct {
	Ignored  []utils.IgnoredLine // lines the reader passes over
	Warnings []*Error            // lines with something to say
}

// Print warns of the notes of path, each line once in a run.
func (n Notes) Print(path string) {
	utils.WarnIgnoredLines(path, n.Ignored)
	WarnProblems(path, n.Warnings)
}
