package lock

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/runtime/runscript"
	"github.com/condatainer/condatainer/internal/utils"
)

// Kind is what a declaration addresses.
type Kind string

const (
	// KindName addresses an artifact by name, optionally constrained.
	KindName Kind = "name"
	// KindPath addresses an immutable overlay by project-relative path.
	KindPath Kind = "path"
	// KindWritable addresses a writable .img, which has no identity to pin.
	KindWritable Kind = "writable"
	// KindExternal addresses a .sqf outside the project — absolute, or reached
	// by climbing out of the root.
	KindExternal Kind = "external"
)

// Pinnable reports whether an artifact can be pinned for this kind.
//
//   - A name is pinnable: the store resolves it by identity.
//   - A project-relative .sqf is pinnable: restore owns that path.
//   - A writable .img has no identity to pin.
//   - An external .sqf is someone else's file, which restore must never write to.
func (k Kind) Pinnable() bool { return k == KindName || k == KindPath }

// Request is one declaration a project makes, merged across every script that
// makes it.
type Request struct {
	// Key is the canonical pin key: module.Dep.Key() for a name, and
	// PathPrefix plus the cleaned relative path for a path.
	Key  string
	Kind Kind
	// Dep is the parsed declaration, set for KindName only.
	Dep module.Dep
	// Path is the cleaned project-relative path, set for the path kinds.
	Path string
	// Fallback is the root-relative pin key a path declaration also answers to when nothing is pinned under Key. Empty when Key is the only reading.
	Fallback string
	// Written is the value as a run was given it, set for a file a run declares. A scan leaves it empty.
	Written string
	// SlotOnly is true when only a #SLOT: names this, as its default or one of its choices.
	SlotOnly bool
	// Scripts are the project-relative scripts that declared this, sorted.
	// Displayed, never serialized: rescanning finds them again.
	Scripts []string
	// first locates the declaration this request was created from, so a problem
	// only decidable after every script has been read still points at a line.
	first Finding
}

// PathCandidates lists the pin keys a request might mean, in preference order: Key, which is relative to the declaring script's folder, then Fallback, which is relative to the project root.
//   - Every other kind returns its own key alone.
func (r Request) PathCandidates() []string {
	if r.Fallback == "" {
		return []string{r.Key}
	}
	return []string{r.Key, r.Fallback}
}

// Declaration is the request as a line writes it: the pin key, and type= when it has one.
//   - Two lines that differ only in type= share a pin key and are resolved apart.
func (r Request) Declaration() string { return declarationOf(r.Key, r.Dep.Type) }

func declarationOf(key string, typ artifact.Type) string {
	if typ == "" {
		return key
	}
	return key + " type=" + string(typ)
}

// unpinnableReason explains why a declaration cannot be pinned and what closes
// it. Kind-specific, because the two are unpinnable for different reasons and
// the reader can only act on the one that applies.
func unpinnableReason(kind Kind, target string) string {
	switch kind {
	case KindWritable:
		return fmt.Sprintf("%s is writable, so it has no identity to pin; freeze it into the project with `condatainer overlay freeze %s overlays/<name>.sqf` and declare that instead",
			target, target)
	default:
		// A `../` declaration is the case worth spelling out: both readings
		// were tried and both escape.
		anchor := ""
		if !path.IsAbs(target) {
			anchor = " (tried relative to the declaring script and to the project root)"
		}
		return fmt.Sprintf("%s is outside the project%s, so restore cannot own that path; copy it under the project and declare that path instead",
			target, anchor)
	}
}

// Finding is a declaration problem the scanner can see without leaving the
// checkout. It is reported rather than raised so the caller decides severity:
// `project lock` lists them, `project validate` fails on them.
type Finding struct {
	Script string `json:"script"`
	Line   int    `json:"line"`
	Text   string `json:"text"`
	Reason string `json:"reason"`
	// Header marks a header the script's reader refused. Its Reason starts with the key.
	Header bool `json:"-"`
	// Unread marks a file that cannot be read, which may be a script.
	Unread bool `json:"-"`
}

// ScanResult is what a project declares.
type ScanResult struct {
	// Requests are unique declarations, sorted by key.
	Requests []Request
	// Scripts are every scanned file, project-relative and sorted.
	Scripts  []string
	Findings []Finding
	// SymlinkedScripts are symlinks to scripts. They are never read.
	SymlinkedScripts []string
	// SymlinkedDirs are symlinks to directories. Their contents are never read.
	SymlinkedDirs []string
}

// Unread lists the findings about files that cannot be read. What they declare is not known.
func (r *ScanResult) Unread() []Finding {
	var out []Finding
	for _, f := range r.Findings {
		if f.Unread {
			out = append(out, f)
		}
	}
	return out
}

// ScanOptions tunes discovery.
type ScanOptions struct {
	// ExcludeDirs are additional directory names to skip anywhere in the tree.
	ExcludeDirs []string
	// Unread is told of a `.gitignore` that cannot be read, which then has no rules. Without it the scan fails there.
	Unread func(error)
}

// Scan walks a project root and returns what its scripts declare.
//
//   - A script is any regular file whose first line is an interpreter line `run` accepts, whatever its name.
//   - Which directories and files are left out is decided by `members`.
//   - A file that cannot be read is a finding, since it may be a script.
//   - Only a script's header block declares, as at run time, so the scanner and the runtime read a script the same way.
func Scan(root string, opts ScanOptions) (*ScanResult, error) {
	m, err := newMembers(root, opts.ExcludeDirs)
	if err != nil {
		return nil, err
	}

	m.unread = opts.Unread

	merged := map[string]*Request{}
	result := &ScanResult{}

	err = walkScripts(root, m, func(path, rel string) error {
		scanned, err := scanScript(path, rel, merged, result)
		if scanned {
			result.Scripts = append(result.Scripts, rel)
		}
		return err
	}, func(path, rel string) { m.noteSymlink(path, rel, result) }, func(rel string, err error) {
		var at *fs.PathError
		if errors.As(err, &at) {
			err = at.Err
		}
		result.Findings = append(result.Findings, Finding{Script: rel, Unread: true, Reason: "cannot be read: " + err.Error()})
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(result.SymlinkedScripts)
	sort.Strings(result.SymlinkedDirs)

	finalize(merged, result)
	return result, nil
}

// finalize turns merged declarations into a sorted result and reports any
// unpinnable one left undeclared.
//
// The marker merges across scripts, so whether one is missing is decidable only
// once every script in scope has been read — which is why this runs here rather
// than as each declaration is parsed.
func finalize(merged map[string]*Request, result *ScanResult) {
	for _, request := range merged {
		sort.Strings(request.Scripts)
		if !request.Kind.Pinnable() {
			finding := request.first
			finding.Reason = unpinnableReason(request.Kind, request.Path)
			result.Findings = append(result.Findings, finding)
		}
		result.Requests = append(result.Requests, *request)
	}
	sort.Slice(result.Requests, func(i, j int) bool {
		if result.Requests[i].Key != result.Requests[j].Key {
			return result.Requests[i].Key < result.Requests[j].Key
		}
		return result.Requests[i].Fallback < result.Requests[j].Fallback
	})
	sort.Strings(result.Scripts)
	sort.Slice(result.Findings, func(i, j int) bool {
		if result.Findings[i].Script != result.Findings[j].Script {
			return result.Findings[i].Script < result.Findings[j].Script
		}
		return result.Findings[i].Line < result.Findings[j].Line
	})
}

// anchorToScript reads a relative path declaration from the folder of the script that wrote it.
//   - The path is then Key; the root-relative reading becomes Fallback when it stays inside the project.
//   - A script at the root, an absolute path and a path that leaves the project from the script's folder are left as written.
func anchorToScript(request Request, script string) Request {
	dir := path.Dir(script)
	if dir == "." || path.IsAbs(request.Path) || (request.Kind != KindPath && request.Kind != KindExternal) {
		return request
	}
	joined := path.Clean(path.Join(dir, request.Path))
	if joined == ".." || strings.HasPrefix(joined, "../") {
		return request
	}
	anchored := Request{Key: PathPrefix + joined, Kind: KindPath, Path: joined}
	if request.Kind == KindPath && request.Key != anchored.Key {
		anchored.Fallback = request.Key
	}
	return anchored
}

// scanScript reads one script's declarations, reporting whether it was read at
// all: a build recipe is skipped and contributes nothing.
func scanScript(path, rel string, merged map[string]*Request, result *ScanResult) (bool, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	if IsBuildRecipe(text) {
		return false, nil
	}

	header, err := runscript.Parse(rel, text)
	result.Findings = append(result.Findings, findingsOf(rel, err)...)
	declare := func(value string, line int, slotOnly bool) {
		request, reason := ParseDeclaration(value)
		if reason != "" {
			result.Findings = append(result.Findings, Finding{
				Script: rel, Line: line, Text: value, Reason: reason})
			return
		}
		request = anchorToScript(request, rel)
		request.SlotOnly = slotOnly
		mergeKey := request.Key + "\x00" + request.Fallback
		have, ok := merged[mergeKey]
		if !ok {
			request.Scripts = []string{rel}
			request.first = Finding{Script: rel, Line: line, Text: value}
			merged[mergeKey] = &request
			return
		}
		// One pin answers both lines, so they cannot ask for two types.
		switch typ := request.Dep.Type; {
		case typ == "" || typ == have.Dep.Type:
		case have.Dep.Type == "":
			have.Dep.Type = typ
		default:
			result.Findings = append(result.Findings, Finding{Script: rel, Line: line, Text: value,
				Reason: fmt.Sprintf("%s is type=%s here and type=%s on another line, and one pin answers both",
					request.Key, typ, have.Dep.Type)})
		}
		have.SlotOnly = have.SlotOnly && slotOnly
		if have.Scripts[len(have.Scripts)-1] != rel {
			have.Scripts = append(have.Scripts, rel)
		}
	}
	for _, d := range header.Deps {
		declare(d.String(), d.Line, false)
	}
	// A slot pins its default and every overlay it lists in choices=: listing one says the project uses it.
	for _, d := range header.Slots {
		for _, name := range d.Declarations() {
			declare(name, d.Line, true)
		}
	}
	return true, nil
}

// findingsOf turns what a script's run header refused into findings, one for each problem, with its line when the reader named one.
func findingsOf(rel string, err error) []Finding {
	var bad *notation.FileError
	if !errors.As(err, &bad) {
		return nil
	}
	out := make([]Finding, len(bad.Problems))
	for i, p := range bad.Problems {
		out[i] = Finding{Script: rel, Line: p.Line, Reason: p.Message(), Header: true}
		if p.Key != "" {
			out[i].Text = p.Key + ":"
		}
	}
	return out
}

// IsBuildRecipe reports whether a script builds an artifact rather than analysing with one.
//   - Only a recipe expands $CNT_BUILD_PREFIX, where a build writes its payload.
//   - A recipe's #DEP: are build dependencies already in that artifact's provenance, so reading them would make the project pin what it never mounts.
func IsBuildRecipe(text []byte) bool {
	return utils.ExpandsBuildPrefix(text)
}

// ParseDeclaration turns one declaration into a Request, or returns why it cannot be one.
//   - The reason is empty exactly when the request is usable.
//   - It is the grammar of `#DEP:` and `exec -o`, so a name classifies the same on the command line and in a script.
//   - A name follows the character rule once `=` and `--` are folded into `/`.
func ParseDeclaration(value string) (Request, string) {
	if utils.IsOverlay(value) || utils.IsSif(value) {
		clean := filepath.ToSlash(filepath.Clean(value))
		kind := KindPath
		switch {
		case utils.IsImg(value):
			kind = KindWritable
		case path.IsAbs(clean), clean == "..", strings.HasPrefix(clean, "../"):
			// Outside the project, so restore has no path it may write.
			kind = KindExternal
		}
		return Request{Key: PathPrefix + clean, Kind: kind, Path: clean}, ""
	}

	if strings.ContainsAny(value, "{}") {
		return Request{}, "a {placeholder} is filled by a helper script, so a project cannot pin it"
	}
	if strings.HasPrefix(value, "/") || strings.HasPrefix(value, "./") || strings.HasPrefix(value, "../") {
		return Request{}, "not an overlay file (.sqf, .img or .sif)"
	}
	dep, err := module.ParseDep(value)
	if err == nil {
		err = module.CheckName(dep.NameVersion(), false)
	}
	if err != nil {
		return Request{}, err.Error()
	}
	if module.IsPathDep(dep.NameVersion()) {
		return Request{}, "an overlay file takes no min=, max= or type="
	}
	if err := dep.CheckRange(); err != nil {
		return Request{}, err.Error()
	}
	return Request{Key: dep.Key(), Kind: KindName, Dep: dep}, ""
}

// parseRequest turns a canonical pin key back into the dependency it
// renders. It is Request.Key's inverse for a named request, and the one place
// that knows a key is not simply a name.
func parseRequest(key string) (module.Dep, error) {
	if path, ok := strings.CutPrefix(key, PathPrefix); ok {
		return module.Dep{}, fmt.Errorf("%q addresses a path, not a name", path)
	}
	return module.ParseDep(key)
}

// walkProject calls fn for everything below root, which can be a link to the folder. A link below it is not followed.
func walkProject(root string, fn fs.WalkDirFunc) error {
	top := root + string(filepath.Separator) // WalkDir enters a linked root only with the separator
	return filepath.WalkDir(top, func(path string, entry fs.DirEntry, err error) error {
		if path == top {
			return err
		}
		return fn(path, entry, err)
	})
}

// walkScripts calls visit for every script, symlink for every symlink it skips, and unread for every file it cannot read, of the project: a regular file, not a symlink, that the members rules keep and whose first line is an interpreter line `run` accepts.
//   - A directory symlink is never followed, and a symlinked script is not read: either can point outside the checkout, and a lock describes the checkout.
func walkScripts(root string, m *members, visit func(path, rel string) error, symlink func(path, rel string), unread func(rel string, err error)) error {
	return walkProject(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		relSlash := filepath.ToSlash(rel)
		if entry.IsDir() {
			ignored, err := m.ignores(relSlash, true)
			if err == nil && ignored {
				return filepath.SkipDir
			}
			return err
		}
		link := entry.Type()&fs.ModeSymlink != 0
		if !link && !entry.Type().IsRegular() {
			return nil
		}
		ignored, err := m.ignores(relSlash, false)
		if err != nil {
			return err
		}
		if link {
			if symlink != nil && !ignored {
				symlink(path, relSlash)
			}
			return nil
		}
		if ignored {
			return nil
		}
		script, err := notation.IsScriptFile(path)
		// A file deleted since the folder was listed is not in the project.
		if err != nil && unread != nil && !errors.Is(err, fs.ErrNotExist) {
			unread(relSlash, err)
		}
		if !script {
			return nil
		}
		return visit(path, relSlash)
	})
}
