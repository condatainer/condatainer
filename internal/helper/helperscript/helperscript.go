// Package helperscript reads the header block of a helper script: what it mounts, the job it asks for, and what its user sets.
//
// It never resolves a dependency, binds a slot, asks a question or starts a job. The caller does those from the Header.
package helperscript

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"sync"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/catalog/source/autoupdate"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/runtime/mount"
	"github.com/condatainer/condatainer/internal/scheduler/jobrequest"
	"github.com/condatainer/condatainer/internal/utils"
)

// Header is what a helper script declares.
type Header struct {
	MinVersion string          // #MIN_VERSION:, or ""
	Desc       string          // #DESC:
	Deps       []mount.DepLine // #DEP:, in the order written
	Slots      []mount.Decl    // #SLOT:, in the order written
	Binds      []string        // #BIND:, as written; the job script fills in a $VAR
	// Resources are #NCPU:, #MEM:, #TIME: and #GPU:, the defaults the flags of helper run and the dashboard override.
	Resources jobrequest.Resources
	Params    []Param       // #PARAM:, in the order written
	Packages  []Package     // #ENV_PACKAGE:, in the order written
	EnvVars   []meta.EnvVar // #ENV_VAR:, in the order written
	// EnvRequired is set when the helper needs a writable environment overlay: by #ENV_REQUIRED:, or by any #ENV_PACKAGE:.
	EnvRequired bool
	Singleton   bool // #SINGLETON:
	// URLMode is #URL_MODE:, "" when the helper declares none, which is the same as URLModeSubdomain.
	URLMode string
}

// header is every header a helper reads, one field for each key.
type header struct {
	MinVersion string `key:"#MIN_VERSION" doc:"The oldest CondaTainer release that reads the file, such as '1.2.0'."` // read by notation.MinVersion before the rest
	Desc       string `key:"#DESC" doc:"A one-line summary."`
	mount.HelperHeader
	jobrequest.Resources
	Params                  []paramLine   `key:"#PARAM" doc:"A setting that '--param' gives when the helper starts. The script reads it as a variable."`
	Packages                []packageLine `key:"#ENV_PACKAGE" doc:"A conda package the writable environment overlay must hold. The helper then requires that overlay."`
	EnvVars                 []envVarLine  `key:"#ENV_VAR" doc:"A variable for the writable environment overlay. A start adds it to the '.env' file of the overlay, unless it is set or unset there. It does not require an overlay."`
	EnvRequired             notation.Flag `key:"#ENV_REQUIRED" doc:"The helper needs a writable environment overlay. Written bare or as 'true'. 'false' leaves it off. A '#ENV_PACKAGE:' line needs no '#ENV_REQUIRED:'."`
	Singleton               notation.Flag `key:"#SINGLETON" doc:"Allows one running instance of the helper for each user. Written bare or as 'true'. 'false' leaves it off."`
	URLMode                 URLMode       `key:"#URL_MODE" doc:"How the link reaches the app: 'subdomain' (the default), or 'strip' or 'base' under '/h/<id>/'. 'strip' removes that prefix from each request, and 'base' keeps it."`
	autoupdate.UpdateHeader `notation:"ignore"`
}

// keys are the headers a helper accepts. One after the header block is reported, not dropped silently.
// It is worked out at the first read, after every table of the package is declared.
var keys = sync.OnceValue(func() []string { return notation.Keys(header{}) })

// oldNames are the renamed and retired names of a helper's headers. The decoder reports those, so they are not unknown.
var oldNames = sync.OnceValue(func() []string {
	_, gone := notation.Names(header{})
	return gone
})

// HeaderStruct is the struct the header block of a helper decodes into, for what lists the names it reads.
func HeaderStruct() any { return header{} }

//go:embed examples
var examples embed.FS

// Examples holds the example files of a helper, under examples/.
func Examples() fs.FS { return examples }

// FileKind names the kind of file this struct reads, for a refusal.
func (header) FileKind() string { return "helper" }

// Read reads the header of the helper script at path.
func Read(path string) (Header, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return Header{}, fmt.Errorf("failed to read helper script: %w", err)
	}
	return Parse(path, text)
}

// Parse reads the header of text, with path naming the script in errors.
//   - A #MIN_VERSION: above the client is reported alone, and only the minimum and the description are returned.
//   - Every line is read, and every problem is returned, joined. What did read is returned with the error, for a caller that reports and goes on.
//   - A header a helper does not read, or one that was retired, is warned about and skipped, so a helper written for a newer client still starts. An option a header does not take is refused.
func Parse(path string, text []byte) (Header, error) {
	h, notes, err := Check(path, text)
	notes.Print(path)
	return h, err
}

// Check is Parse that returns what Parse warns of, and prints nothing.
func Check(path string, text []byte) (Header, notation.Notes, error) {
	var notes notation.Notes
	minVersion, newer, err := notation.MinVersion(text)
	var h header
	if err != nil {
		// Only the version is reported. The description is kept, so a list still shows it.
		_, _ = notation.DecodeHeader(text, &h)
		return Header{MinVersion: minVersion, Desc: h.Desc}, notes, notation.InFile(path, err)
	}
	unread, ignored := unknown(text)
	notes.Ignored = append(notation.StrayLines(notation.Stray(text, keys()...)), ignored...)
	warns, headerErr := notation.DecodeHeader(text, &h, unread...)
	retired, headerErr := notation.SplitRetired(headerErr)
	notes.Warnings = append(warns, retired...)
	if newer != nil {
		notes.Warnings = append(notes.Warnings, newer)
	}
	problems := []error{headerErr}
	add := func(err error) {
		if err != nil {
			problems = append(problems, err)
		}
	}

	out := Header{
		MinVersion:  minVersion,
		Desc:        h.Desc,
		Resources:   h.Resources,
		EnvRequired: bool(h.EnvRequired) || len(h.Packages) > 0,
		Singleton:   bool(h.Singleton),
		URLMode:     string(h.URLMode),
	}
	for _, line := range h.Deps {
		dep, err := line.Read()
		if err == nil && dep.Path != "" {
			err = notation.ErrorAt("#DEP", line.Line, "a helper names overlays, and %s is a file", dep.Path)
		}
		add(err)
		if err == nil {
			out.Deps = append(out.Deps, dep)
		}
	}
	for _, line := range h.Binds {
		bind, err := line.Read()
		add(err)
		if err == nil {
			out.Binds = append(out.Binds, bind)
		}
	}
	slots, err := mount.Helper(h.Slots)
	out.Slots = slots
	add(err)
	out.Params, err = readParams(h.Params)
	add(err)
	out.Packages, err = readPackages(h.Packages)
	add(err)
	out.EnvVars, err = readEnvVars(h.EnvVars)
	add(err)

	return out, notes, notation.InFile(path, problems...)
}

// unknown is each header a helper does not read: its key, and the ignored line that says so.
func unknown(text []byte) (out []string, ignored []utils.IgnoredLine) {
	for _, a := range notation.Scan(text) {
		if slices.Contains(keys(), a.Key) || slices.Contains(oldNames(), a.Key) {
			continue
		}
		out = append(out, a.Key)
		ignored = append(ignored, utils.IgnoredLine{Line: a.Line, Text: a.Key + ": " + notation.NotAHeader(header{}.FileKind())})
	}
	return out, ignored
}

// DepValues lists each #DEP: as its declaration: a name with its range, or a file as written.
func (h Header) DepValues() []string {
	out := make([]string, len(h.Deps))
	for i, d := range h.Deps {
		out[i] = d.String()
	}
	return out
}
