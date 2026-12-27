package source

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/catalog/source/autoupdate"
	"github.com/condatainer/condatainer/internal/catalog/source/upstream"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/runtime/mount"
)

// Upstream is what Update asks for versions and downloads.
type Upstream interface {
	Versions(ctx context.Context, u autoupdate.Update) (upstream.Versions, error)
	Exists(ctx context.Context, url string) (missing bool, err error)
}

// maxDepRounds is how often the source=dep lines run while a list still changes.
const maxDepRounds = 5

// updating is a file of a run: its text as it stands, and its lines.
type updating struct {
	file
	before, text []byte
	lines        []*running
}

// running is one line of a run, with what it has done.
type running struct {
	updateLine
	edits, warnings []Finding
	failure         string
	partial         bool // failure is of a part of the line, and the rest was done
	lost            int
}

type updater struct {
	up     Upstream
	maxNew int
	files  []*updating
}

// UpdateOptions is how a run of Update behaves.
type UpdateOptions struct {
	DryRun bool // write nothing
	// MaxNew is how many versions a line may add at once, DefaultMaxNew when 0.
	// A line with a named regex=, or of source=dep, has no limit.
	MaxNew int
}

// Update rewrites what the #AUTOUPDATE: lines of the files the paths name target, from what their sources give.
//   - A line that fails is reported and left as written, and the others go on.
//   - Lines of source=dep run after the others, and again while a list changes.
//   - A rewrite that leaves lint with an error is not made.
//   - Files are written at the end, and not at all with DryRun or when ctx is done.
//   - A file that cannot be written, or was edited during the run, is left as it is. Its changed lines are reported as failed.
func Update(ctx context.Context, paths []string, kind Kind, opts UpdateOptions, up Upstream) (UpdateResult, error) {
	if kind == KindRun {
		return UpdateResult{}, fmt.Errorf("%w: a run script is not updated; --kind is build or helper", ErrKind)
	}
	files, err := collect(paths, kind, []Kind{KindBuild, KindHelper})
	if err != nil {
		return UpdateResult{}, err
	}
	res := UpdateResult{Result: Result{Checked: len(files)}}
	u := &updater{up: up, maxNew: cmp.Or(opts.MaxNew, DefaultMaxNew)}
	found := map[*updating][]Finding{}
	for _, f := range files {
		text, err := os.ReadFile(f.path)
		if err != nil {
			return UpdateResult{}, err
		}
		s := &updating{file: f, before: text, text: text}
		c := checkFile(f, text)
		res.Lines += c.count
		// A line that did not decode, or a file that did not read, is not run.
		res.Failed += c.broken
		for _, l := range c.lines {
			if !l.bad {
				s.lines = append(s.lines, &running{updateLine: l})
			}
		}
		found[s] = c.found
		u.files = append(u.files, s)
	}

	for _, s := range u.files {
		for _, l := range s.lines {
			if l.Source != "dep" {
				u.run(ctx, s, l)
			}
		}
	}
	for round, changed := 0, true; changed && round < maxDepRounds; round++ {
		changed = false
		for _, s := range u.files {
			for _, l := range s.lines {
				if l.Source == "dep" {
					changed = u.run(ctx, s, l) || changed
				}
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return UpdateResult{}, err
	}

	for _, s := range u.files {
		changed := !bytes.Equal(s.before, s.text)
		if changed && !opts.DryRun {
			if err := rewrite(s.path, s.before, s.text); err != nil {
				s.unwritten(err)
				changed = false
			}
		}
		edits := []Finding{}
		all := found[s]
		for _, l := range s.lines {
			edits = append(edits, l.edits...)
			all = append(all, l.warnings...)
			res.Lost += l.lost
			if l.failure != "" {
				res.Failed++
				if l.partial {
					res.Partial++
				}
				all = append(all, s.finding(l, SeverityError, l.failure))
			}
		}
		slices.SortStableFunc(edits, byLine)
		slices.SortStableFunc(all, byLine)
		res.Edits = append(res.Edits, edits...)
		res.Findings = append(res.Findings, all...)
		if changed {
			res.Changed = append(res.Changed, s.display)
		}
	}
	return res, nil
}

// unwritten turns the edits of s into failures, since err kept them from its file.
func (s *updating) unwritten(err error) {
	for _, l := range s.lines {
		if len(l.edits) > 0 {
			l.edits, l.lost = nil, 0
			l.failure, l.partial = "not written: "+err.Error(), false
		}
	}
}

// finding is a report about a line. A message from an upstream is put on one line.
func (s *updating) finding(l *running, severity Severity, message string) Finding {
	return Finding{File: s.display, Line: l.Line, Key: autoupdate.Key, Severity: severity,
		Message: l.Target + ": " + strings.Join(strings.Fields(message), " ")}
}

// run does one line, and reports whether it changed the file. A failure is kept on the line until a later run of it succeeds.
func (u *updater) run(ctx context.Context, s *updating, l *running) bool {
	if ctx.Err() != nil {
		return false
	}
	out, err := u.apply(ctx, s, l)
	if err == nil && out.text != nil {
		candidate := scanned{file: s.file, text: out.text}
		findings, _ := candidate.lint(LevelRetired)
		if i := slices.IndexFunc(findings, func(f Finding) bool { return f.Severity == SeverityError }); i >= 0 {
			err = fmt.Errorf("not written, since the result has an error: %s: %s", findings[i].Key, findings[i].Message)
		}
	}
	if err != nil {
		l.failure, l.partial = err.Error(), false
		return false
	}
	l.failure, l.partial = strings.Join(out.failed, "; "), len(out.failed) > 0
	for _, w := range out.warnings {
		if f := s.finding(l, SeverityWarning, w); !slices.Contains(l.warnings, f) {
			l.warnings = append(l.warnings, f)
		}
	}
	if out.text == nil {
		return false
	}
	s.text = out.text
	l.lost += out.lost
	l.edits = append(l.edits, s.finding(l, "", strings.Join(out.said, "; ")))
	return true
}

// outcome is what a line comes to: the new text, or nil when nothing changes, and what to say of it.
type outcome struct {
	text           []byte
	said, warnings []string
	lost           int
	failed         []string // the parts of the line that could not be done, beside the ones that were
}

func (u *updater) apply(ctx context.Context, s *updating, l *running) (outcome, error) {
	doc, err := declaredIn(s.file, s.text)
	if err != nil {
		return outcome{}, err
	}
	switch {
	case l.target.kind == "dep":
		return u.applyDep(ctx, s, l)
	case l.target.kind == "slot" && perDistro(doc, l.target.name):
		return u.applyPerDistro(ctx, s, l, doc)
	}
	return u.applyList(ctx, s, l, s.text, doc, "")
}

func (u *updater) applyDep(ctx context.Context, s *updating, l *running) (outcome, error) {
	var out outcome
	given, err := u.up.Versions(ctx, l.Update)
	if err != nil {
		return out, err
	}
	offered := slices.DeleteFunc(slices.Clone(given.Values), func(v string) bool { return given.Withdrawn[v] })
	change, wrote, err := depRewrite(s.text, l.target, offered, l.Min, l.Max)
	if err != nil || change == nil {
		return out, err
	}
	out.said = []string{"now " + wrote}
	out.text, err = notation.Apply(s.text, []notation.Rewrite{*change})
	return out, err
}

// applyPerDistro updates the line of each distro, filled from that distro's recipes. A line that cannot be filled does not stop the others.
func (u *updater) applyPerDistro(ctx context.Context, s *updating, l *running, doc declared) (outcome, error) {
	var out outcome
	lines := slotLines(doc, l.target.name)
	// A source that cannot be read fails the line once, not once for each distro.
	if _, err := sourceModules(s.file, u.held()); err != nil {
		return out, err
	}
	text := s.text
	for _, line := range lines {
		one := doc
		one.slots = []mount.Decl{line}
		got, err := u.applyList(ctx, s, l, text, one, line.Distro)
		prefix := "distro=" + line.Distro + ": "
		if err != nil {
			out.failed = append(out.failed, prefix+err.Error())
			continue
		}
		for _, w := range got.warnings {
			out.warnings = append(out.warnings, prefix+w)
		}
		if got.text == nil {
			continue
		}
		text, out.text = got.text, got.text
		out.lost += got.lost
		out.said = append(out.said, prefix+strings.Join(got.said, ", "))
	}
	if len(out.failed) == len(lines) {
		return out, errors.New(strings.Join(out.failed, "; "))
	}
	return out, nil
}

// held is the text of each file as the run has it, which stands for the one on disk.
func (u *updater) held() map[string][]byte {
	held := map[string][]byte{}
	for _, f := range u.files {
		held[f.path] = f.text
	}
	return held
}

// applyList updates the list of l's target in text, which declares doc. distro is that of a distro= slot line, else "".
func (u *updater) applyList(ctx context.Context, s *updating, l *running, text []byte, doc declared, distro string) (outcome, error) {
	var out outcome
	current, err := readList(text, l.target, doc)
	if err != nil {
		return out, err
	}
	var given upstream.Versions
	if l.Source == "dep" {
		if l.target.kind == "slot" {
			given.Values, err = releases(s.file, path.Join(distro, current.module), u.held())
		} else {
			given.Values, err = providers(s.file, l.target.name, doc, u.held())
		}
	} else {
		given, err = u.up.Versions(ctx, l.Update)
	}
	if err != nil {
		return out, err
	}

	rule := listRule{min: l.Min, max: l.Max, latest: l.Mode == "latest", ownSource: l.Source == "dep", keep: int(l.Keep)}
	// A named regex= passes only versions, and source=dep reads the source's own recipes, so many at once are releases.
	if !rule.ownSource && !autoupdate.Named(l.Regex) {
		rule.maxNew = u.maxNew
	}
	change, err := current.compare(given.Values, given.Withdrawn, rule)
	if err != nil {
		return out, err
	}
	entries := change.keep
	var added []string
	for _, v := range change.fresh {
		if l.target.kind == "ph" {
			if why := u.download(ctx, text, l.target.name, v); why != "" {
				out.warnings = append(out.warnings, v+" is not added: "+why)
				continue
			}
		}
		added = append(added, v)
		entries = append(entries, current.entry(v))
	}
	entries, old := newestOf(entries, rule.keep)
	change.cut = append(change.cut, old...)
	if len(added)+len(change.gone)+len(change.cut) == 0 {
		return out, nil
	}
	if len(entries) == 0 {
		return out, fmt.Errorf("no value would be left, so nothing is changed")
	}
	for _, v := range change.gone {
		out.warnings = append(out.warnings, v+" is gone from the source, so it is removed")
	}
	out.lost = len(change.gone)

	rewrites := []notation.Rewrite{{Line: current.line, Option: current.option, Value: current.write(entries)}}
	if len(added) > 0 {
		out.said = append(out.said, "added "+strings.Join(added, ", "))
	}
	if removed := append(slices.Clone(change.gone), change.cut...); len(removed) > 0 {
		out.said = append(out.said, "removed "+strings.Join(removed, ", "))
	}
	if def := current.newDefault(entries, l.UpdateDefault); def != "" {
		written := current.entry(def).written
		rewrites = append(rewrites, notation.Rewrite{Line: current.line, Option: "default", Value: written, Before: "sort"})
		out.said = append(out.said, "default "+written)
	}
	out.text, err = notation.Apply(text, rewrites)
	return out, err
}

var link = regexp.MustCompile("https?://[^\\s\"'`<>\\\\]+")

// download says why a link of text that holds {{axis}} gives no file for value, or "" when each one does.
// A link with another placeholder or a variable in it cannot be asked for.
func (u *updater) download(ctx context.Context, text []byte, axis, value string) string {
	token := "{{" + axis + "}}"
	asked := map[string]bool{}
	for _, found := range link.FindAllString(string(text), -1) {
		if !strings.Contains(found, token) {
			continue
		}
		url := strings.TrimRight(strings.ReplaceAll(found, token, value), ".,;:)]}")
		if asked[url] || strings.Contains(url, "{{") || strings.Contains(url, "$") {
			continue
		}
		asked[url] = true
		missing, err := u.up.Exists(ctx, url)
		switch {
		case err != nil:
			return strings.Join(strings.Fields(err.Error()), " ")
		case missing:
			return url + " is not there"
		}
	}
	return ""
}
