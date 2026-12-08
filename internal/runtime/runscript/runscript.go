// Package runscript reads the header block of a script `run` executes: what it mounts and how its container starts.
//
// It never resolves a dependency, binds a slot or starts a container. The caller does those from the Header.
package runscript

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sync"

	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/runtime/mount"
	"github.com/condatainer/condatainer/internal/scheduler/jobrequest"
)

// Header is what a run script declares.
type Header struct {
	Desc     string          // #DESC:
	Deps     []mount.DepLine // #DEP:, in the order written
	Slots    []mount.Decl    // #SLOT:, in the order written
	Binds    []string        // #BIND:, as written; a $VAR is filled in where the container starts
	Writable bool            // #WRITABLE:
	Fakeroot bool            // #FAKEROOT:
	// Job is #NCPU: to #ACCOUNT:, which the scheduler compares with the native directives and chooses from.
	Job jobrequest.Request
}

// header is every header a run script reads, one field for each key.
type header struct {
	MinVersion string `key:"#MIN_VERSION" doc:"The oldest CondaTainer release that reads the file, such as '1.2.0'."` // read by notation.MinVersion before the rest
	Desc       string `key:"#DESC" doc:"A one-line summary."`
	mount.RunHeader
	jobrequest.RunResources
	jobrequest.Control
	Writable notation.Flag `key:"#WRITABLE" doc:"Mounts '.img' overlays writable. Written bare or as 'true'. 'false' leaves it off. An array job cannot use it."`
	Fakeroot notation.Flag `key:"#FAKEROOT" doc:"Runs with fakeroot privileges. Written bare or as 'true'. 'false' leaves it off."`
}

// keys are the headers a run script reads. One after the header block is reported, not dropped silently.
// It is worked out at the first read, after every table of the package is declared.
var keys = sync.OnceValue(func() []string { return notation.Keys(header{}) })

// HeaderStruct is the struct the header block of a run script decodes into, for what lists the names it reads.
func HeaderStruct() any { return header{} }

//go:embed examples
var examples embed.FS

// Examples holds the example files of a run script, under examples/.
func Examples() fs.FS { return examples }

// FileKind names the kind of file this struct reads, for a refusal.
func (header) FileKind() string { return "run script" }

// passed are the headers a run script carries for another reader, which Parse passes over.
//   - cnt's updater reads #AUTOUPDATE:, and nothing in this client does.
//   - Any other header is refused, so a typo or a header of another kind of file never drops silently.
var passed = []string{"#AUTOUPDATE"}

// Read reads the run header of the script at path.
func Read(path string) (Header, error) {
	h, problems, err := read(path)
	if err != nil {
		return Header{}, err
	}
	return h, problems.all(path)
}

// ReadMounts reads the run header of the script at path, and refuses only a problem of #DEP: or #SLOT:, which say what the script mounts.
//   - A problem of any other header is left for run, so it never stops what the script mounts from being installed.
func ReadMounts(path string) (Header, error) {
	h, problems, err := read(path)
	if err != nil {
		return Header{}, err
	}
	return h, problems.mounts(path)
}

func read(path string) (Header, problems, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return Header{}, nil, fmt.Errorf("failed to read script: %w", err)
	}
	h, notes, p := parse(text)
	notes.Print(path)
	return h, p, nil
}

// Parse reads the run header of text, with path naming the script in errors.
//   - Every line is read, and every problem is returned, joined. What did read is returned with the error, for a caller that reports and goes on.
//   - #DEP: lines mount in the order written, and a name may repeat: each release mounts at its own prefix.
//   - A resource line's condition names a slot or a group the script declares.
func Parse(path string, text []byte) (Header, error) {
	h, notes, err := Check(path, text)
	notes.Print(path)
	return h, err
}

// Check is Parse that returns what Parse warns of, and prints nothing.
func Check(path string, text []byte) (Header, notation.Notes, error) {
	h, notes, p := parse(text)
	return h, notes, p.all(path)
}

func parse(text []byte) (Header, notation.Notes, problems) {
	var p problems
	var notes notation.Notes
	// A script for a newer client reports that alone. It stops what the script mounts too.
	_, newer, err := notation.MinVersion(text)
	if err != nil {
		p.add(err, true)
		return Header{}, notes, p
	}
	if newer != nil {
		notes.Warnings = append(notes.Warnings, newer)
	}
	notes.Ignored = notation.StrayLines(notation.Stray(text, keys()...))
	var h header
	warns, headerErr := notation.DecodeHeader(text, &h, passed...)
	notes.Warnings = append(notes.Warnings, warns...)
	p.decoded(headerErr)

	out := Header{Desc: h.Desc, Writable: bool(h.Writable), Fakeroot: bool(h.Fakeroot),
		Job: jobrequest.Request{Resources: h.RunResources, Control: h.Control}}
	for _, line := range h.Deps {
		dep, err := line.Read()
		p.add(err, true)
		if err == nil {
			out.Deps = append(out.Deps, dep)
		}
	}
	for _, line := range h.Binds {
		bind, err := line.Read()
		p.add(err, false)
		if err == nil {
			out.Binds = append(out.Binds, bind)
		}
	}
	slots, err := mount.Run(h.Slots)
	out.Slots = slots
	p.add(err, true)
	p.add(h.RunResources.Check(declared(h.Slots)), false)
	return out, notes, p
}

// problem is one problem of a run header, and whether it is a problem of what the script mounts.
type problem struct {
	err   error
	mount bool
}

type problems []problem

func (p *problems) add(err error, mount bool) {
	if err != nil {
		*p = append(*p, problem{err, mount})
	}
}

// decoded adds each problem the decoder found, with the key it names.
func (p *problems) decoded(err error) {
	list := []error{err}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		list = joined.Unwrap()
	}
	for _, e := range list {
		var at *notation.Error
		p.add(e, errors.As(e, &at) && (at.Key == "#DEP" || at.Key == "#SLOT"))
	}
}

func (p problems) all(path string) error { return p.join(path, false) }

func (p problems) mounts(path string) error { return p.join(path, true) }

func (p problems) join(path string, mountsOnly bool) error {
	var errs []error
	for _, q := range p {
		if q.mount || !mountsOnly {
			errs = append(errs, q.err)
		}
	}
	return notation.InFile(path, errs...)
}

// declared lists the slot and group names a condition may use.
func declared(lines []mount.RunLine) []string {
	var names []string
	for _, l := range lines {
		names = append(names, l.Name)
		if l.Group != "" {
			names = append(names, l.Group)
		}
	}
	return names
}

// DepValues lists each #DEP: as its declaration: a name with its range, or a file as written.
func (h Header) DepValues() []string {
	out := make([]string, len(h.Deps))
	for i, d := range h.Deps {
		out[i] = d.String()
	}
	return out
}
