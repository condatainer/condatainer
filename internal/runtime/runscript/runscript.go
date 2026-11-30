// Package runscript reads the header block of a script `run` executes: what it mounts and how its container starts.
//
// It never resolves a dependency, binds a slot or starts a container. The caller does those from the Header.
package runscript

import (
	"errors"
	"fmt"
	"os"

	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/runtime/mount"
)

// Header is what a run script declares.
type Header struct {
	Desc     string          // #DESC:
	Deps     []mount.DepLine // #DEP:, in the order written
	Slots    []mount.Decl    // #SLOT:, in the order written
	Binds    []string        // #BIND:, as written; a $VAR is expanded where the container starts
	Writable bool            // #WRITABLE:
	Fakeroot bool            // #FAKEROOT:
}

// header is every header a run script reads, one field for each key.
type header struct {
	Desc     string           `key:"#DESC"`
	Deps     []mount.RunDep   `key:"#DEP"`
	Slots    []mount.RunLine  `key:"#SLOT"`
	Binds    []mount.BindLine `key:"#BIND"`
	Writable notation.Flag    `key:"#WRITABLE"`
	Fakeroot notation.Flag    `key:"#FAKEROOT"`
}

// keys are the headers a run script reads. One after the header block is reported, not dropped silently.
var keys = notation.Keys(header{})

// passed are the headers a run script carries for another reader, which Parse passes over.
//   - The scheduler reads the resource and job-control headers from the same file.
//   - cnt's updater reads #AUTOUPDATE:, and nothing in this client does.
//   - Any other header is refused, so a typo or a header of another kind of file never drops silently.
var passed = []string{"#NCPU", "#MEM", "#TIME", "#GPU", "#NAME", "#OUTPUT", "#ERROR", "#PARTITION", "#ACCOUNT", "#AUTOUPDATE"}

// Read reads the run header of the script at path.
func Read(path string) (Header, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return Header{}, fmt.Errorf("failed to read script: %w", err)
	}
	return Parse(path, text)
}

// Parse reads the run header of text, with path naming the script in errors.
//   - Every line is read, and every problem is returned, joined. What did read is returned with the error, for a caller that reports and goes on.
//   - #DEP: lines mount in the order written, and a name may repeat: each release mounts at its own prefix.
func Parse(path string, text []byte) (Header, error) {
	notation.WarnStray(path, notation.Stray(text, keys...))
	var h header
	problems := []error{notation.DecodeHeader(text, &h, passed...)}

	out := Header{Desc: h.Desc, Writable: bool(h.Writable), Fakeroot: bool(h.Fakeroot)}
	for _, line := range h.Deps {
		dep, err := line.Read()
		problems = append(problems, err)
		if err == nil {
			out.Deps = append(out.Deps, dep)
		}
	}
	for _, line := range h.Binds {
		bind, err := line.Read()
		problems = append(problems, err)
		if err == nil {
			out.Binds = append(out.Binds, bind)
		}
	}
	slots, err := mount.Run(h.Slots)
	out.Slots = slots
	problems = append(problems, err)

	if err := errors.Join(problems...); err != nil {
		return out, fmt.Errorf("%s: %w", path, err)
	}
	return out, nil
}

// DepValues lists each #DEP: as its declaration: a name with its range, or a file as written.
func (h Header) DepValues() []string {
	out := make([]string, len(h.Deps))
	for i, d := range h.Deps {
		out[i] = d.String()
	}
	return out
}
