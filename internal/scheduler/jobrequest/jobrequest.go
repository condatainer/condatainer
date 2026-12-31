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
	Slots map[string]subject.Subject `part:"slot.*" doc:"Use the line only when the slot or group matches: the start of an overlay name by whole parts, a list of them, or 'regex:' and a pattern. A group matches by short name. The first line that matches wins, and a line with no condition is the fallback."`
	Line  int                        `part:",line"`
}

func (l SlotLine[T]) conditional() bool { return len(l.Slots) > 0 }

// RunResources is the part of a run script's header that says what the job needs. A header may be written on several lines, each with its own conditions.
type RunResources struct {
	Nrank []SlotLine[Count]          `key:"#NRANK" doc:"The MPI ranks of the job, such as '8'. Without it, the job has one."`
	Nnode []SlotLine[Count]          `key:"#NNODE" doc:"The nodes the ranks are spread over evenly, such as '2'. Without it, the scheduler places the ranks."`
	Ncpu  []SlotLine[Count]          `key:"#NCPU" doc:"The CPUs the job asks for, for each rank, such as '16'."`
	Mem   []SlotLine[units.Size]     `key:"#MEM" doc:"The memory the job asks for, for each rank, such as '24G'. A bare number is in GiB."`
	Time  []SlotLine[units.Duration] `key:"#TIME" doc:"The time limit of the job, such as '2h'. A bare number is in hours."`
	Gpu   []SlotLine[GPU]            `key:"#GPU" doc:"The GPUs the job asks for, for each rank: a count, a type, or both as 'a100:2'."`
}

// Resources is the part of a recipe's or a helper's header that says what the job needs: one line each, and no condition.
type Resources struct {
	Ncpu Line[Count]          `key:"#NCPU" doc:"The CPUs the job asks for, such as '16'."`
	Mem  Line[units.Size]     `key:"#MEM" doc:"The memory the job asks for, such as '24G'. A bare number is in GiB."`
	Time Line[units.Duration] `key:"#TIME" doc:"The time limit of the job, such as '2h'. A bare number is in hours."`
	Gpu  Line[GPU]            `key:"#GPU" doc:"The GPUs the job asks for: a count, a type, or both as 'a100:2'."`
}

// Request is what the resources ask for, as the scheduler takes it: each header written becomes its one line, with no condition.
func (r Resources) Request() Request {
	var out Request
	out.Resources.Ncpu = plain(r.Ncpu)
	out.Resources.Mem = plain(r.Mem)
	out.Resources.Time = plain(r.Time)
	out.Resources.Gpu = plain(r.Gpu)
	return out
}

// Set reports whether any resource header is written.
func (r Resources) Set() bool {
	return r.Ncpu.Line > 0 || r.Mem.Line > 0 || r.Time.Line > 0 || r.Gpu.Line > 0
}

func plain[T any](l Line[T]) []SlotLine[T] {
	if l.Line == 0 {
		return nil
	}
	return []SlotLine[T]{{Value: l.Value, Line: l.Line}}
}

// Control is the part of a run script's header that names the job and says where it goes.
type Control struct {
	Name      Line[Name] `key:"#NAME" doc:"The job name: letters, digits, '.', '_' and '-'."`
	Output    TextLine   `key:"#OUTPUT" doc:"The file for the job stdout. A relative path starts from the directory the job is submitted from."`
	Error     TextLine   `key:"#ERROR" doc:"The file for the job stderr. A relative path starts from the directory the job is submitted from. Without it, stderr goes to the output file."`
	Partition Line[Text] `key:"#PARTITION" doc:"The partition to submit to."`
	Account   Line[Text] `key:"#ACCOUNT" doc:"The account to submit under."`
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
	out = appendWritten(out, "#NRANK", r.Nrank)
	out = appendWritten(out, "#NNODE", r.Nnode)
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
