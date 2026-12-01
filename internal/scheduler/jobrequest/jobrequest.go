// Package jobrequest reads what a script's job headers ask a scheduler for, before any job exists: its resources, and the job's name and where it goes.
//
// Each kind's header struct embeds the parts it reads, and one decode fills them. The scheduler compares them with the native directives.
package jobrequest

import (
	"slices"

	"github.com/condatainer/condatainer/internal/runtime/mount/subject"
	"github.com/condatainer/condatainer/internal/utils/units"
)

// Line is a header line that takes one value and no option. Line is 0 when the header is absent.
type Line[T any] struct {
	Value T   `part:",value"`
	Line  int `part:",line"`
}

// TextLine is a header line kept as written, quotes included, such as a path that may hold a space.
type TextLine struct {
	Text Text `part:",text"`
	Line int  `part:",line"`
}

// SlotLine is a run script's resource line: a value, and the slots it is conditional on.
type SlotLine[T any] struct {
	Value T                          `part:",value"`
	Slots map[string]subject.Subject `part:"slot.*"`
	Line  int                        `part:",line"`
}

func (l SlotLine[T]) conditional() bool { return len(l.Slots) > 0 }

// RunResources is the part of a run script's header that says what the job needs. A header may be written on several lines, each with its own conditions.
type RunResources struct {
	Ncpu []SlotLine[CPUs]           `key:"#NCPU"`
	Mem  []SlotLine[units.Size]     `key:"#MEM"`
	Time []SlotLine[units.Duration] `key:"#TIME"`
	Gpu  []SlotLine[GPU]            `key:"#GPU"`
}

// Control is the part of a run script's header that names the job and says where it goes.
type Control struct {
	Name      Line[Name] `key:"#NAME"`
	Output    TextLine   `key:"#OUTPUT"`
	Error     TextLine   `key:"#ERROR"`
	Partition Line[Text] `key:"#PARTITION"`
	Account   Line[Text] `key:"#ACCOUNT"`
}

// Request is what a script's job headers ask for, as its kind's reader decoded them.
type Request struct {
	Resources RunResources
	Control   Control
}

// Requests reports whether any job header is written, which makes the script a job.
func (r Request) Requests() bool {
	c := r.Control
	return len(r.Resources.Written()) > 0 || c.Name.Line > 0 || c.Output.Line > 0 || c.Error.Line > 0 || c.Partition.Line > 0 || c.Account.Line > 0
}

// Written is one resource line as written: its key, its line, and whether it has a condition.
type Written struct {
	Key         string
	Line        int
	Conditional bool
}

// Written lists every resource line, in the order of the file.
func (r RunResources) Written() []Written {
	var out []Written
	out = appendWritten(out, "#NCPU", r.Ncpu)
	out = appendWritten(out, "#MEM", r.Mem)
	out = appendWritten(out, "#TIME", r.Time)
	out = appendWritten(out, "#GPU", r.Gpu)
	slices.SortStableFunc(out, func(a, b Written) int { return a.Line - b.Line })
	return out
}

func appendWritten[T any](out []Written, key string, lines []SlotLine[T]) []Written {
	for _, l := range lines {
		out = append(out, Written{Key: key, Line: l.Line, Conditional: l.conditional()})
	}
	return out
}
