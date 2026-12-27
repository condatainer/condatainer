package source

import (
	"cmp"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/catalog/source/autoupdate"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/runtime/mount"
)

// UpdateResult is what CheckUpdates or Update read, found and changed.
type UpdateResult struct {
	Result
	Lines int // the #AUTOUPDATE: lines read
	// Edits says what each line rewrote.
	Edits  []Finding
	Failed int // the lines that failed or were refused
	// Partial is how many of the Failed lines did a part of their work.
	Partial int
	Lost    int // the values removed because their source no longer gives them
}

func byLine(a, b Finding) int { return cmp.Compare(a.Line, b.Line) }

// CheckUpdates reports what is wrong with the #AUTOUPDATE: lines of the recipes and helpers the paths name, using no network.
//   - kind is as Lint takes it, and is build or helper.
//   - A file with such a line that its reader refuses reports the reader's problems, and its lines are not checked.
func CheckUpdates(paths []string, kind Kind) (UpdateResult, error) {
	if kind == KindRun {
		return UpdateResult{}, fmt.Errorf("%w: a run script is not updated; --kind is build or helper", ErrKind)
	}
	files, err := collect(paths, kind, []Kind{KindBuild, KindHelper})
	if err != nil {
		return UpdateResult{}, err
	}
	res := UpdateResult{Result: Result{Checked: len(files)}}
	for _, f := range files {
		text, err := os.ReadFile(f.path)
		if err != nil {
			return UpdateResult{}, err
		}
		c := checkFile(f, text)
		res.Lines += c.count
		slices.SortStableFunc(c.found, byLine)
		res.Findings = append(res.Findings, c.found...)
	}
	return res, nil
}

// declared is what a file holds that an #AUTOUPDATE: line can target.
type declared struct {
	module string // the module a build recipe builds, "" for a helper
	axes   map[string][]recipe.AxisLine
	slots  []mount.Decl
	params []helperscript.Param
	deps   []module.Dep // each #DEP: that names a module
}

// updateLine is one #AUTOUPDATE: line that decoded.
type updateLine struct {
	autoupdate.Update
	target updateTarget
	bad    bool // the line has a problem, so it is not run
}

// checked is the #AUTOUPDATE: lines of a file, and what is wrong with them.
type checked struct {
	count  int // the lines written, those that did not decode included
	lines  []updateLine
	broken int // the lines that cannot be run
	found  []Finding
}

// checkFile reads the #AUTOUPDATE: lines of a file and reports what is wrong with them.
func checkFile(f file, text []byte) checked {
	var annotations []notation.Annotation
	for _, a := range notation.Scan(text) {
		if a.Key == autoupdate.Key {
			annotations = append(annotations, a)
		}
	}
	out := checked{count: len(annotations),
		found: noted(f.display, notation.Notes{Ignored: notation.StrayLines(notation.Stray(text, autoupdate.Key))})}
	if len(annotations) == 0 {
		return out
	}
	doc, err := declaredIn(f, text)
	if err != nil {
		out.broken = out.count
		out.found = append(out.found, problems(f.display, err)...)
		return out
	}
	owners := map[string]int{}
	for _, a := range annotations {
		var u autoupdate.Update
		warns, err := notation.Decode(a, &u)
		out.found = append(out.found, noted(f.display, notation.Notes{Warnings: warns})...)
		if err != nil {
			out.broken++
			out.found = append(out.found, problems(f.display, notation.InFile(f.display, err))...)
			continue
		}
		line := updateLine{Update: u}
		report := func(severity Severity, format string, args ...any) {
			line.bad = line.bad || severity == SeverityError
			out.found = append(out.found, Finding{File: f.display, Line: u.Line, Key: autoupdate.Key, Severity: severity, Message: fmt.Sprintf(format, args...)})
		}
		if first, taken := owners[u.Target]; taken {
			report(SeverityError, "%s is the target of line %d too", u.Target, first)
		} else {
			owners[u.Target] = u.Line
			line.target = checkUpdate(u, doc, report)
		}
		if line.bad {
			out.broken++
		}
		out.lines = append(out.lines, line)
	}
	return out
}

// declaredIn reads a file with the reader of its kind.
func declaredIn(f file, text []byte) (declared, error) {
	var doc declared
	if f.kind == KindHelper {
		h, _, err := helperscript.Check(f.display, text)
		if err != nil {
			return doc, err
		}
		doc.slots, doc.params = h.Slots, h.Params
		for _, line := range h.Deps {
			if line.Path == "" {
				doc.deps = append(doc.deps, line.Dep)
			}
		}
		return doc, nil
	}
	rec, _, err := recipe.Check(f.name, text)
	if err != nil {
		return doc, err
	}
	doc.module, doc.axes = moduleOf(rec).name, rec.Axes
	for _, raw := range rec.Deps {
		dep, err := module.ParseDep(raw)
		if err != nil {
			return doc, err
		}
		doc.deps = append(doc.deps, dep)
	}
	return doc, nil
}

// updateTarget is what an #AUTOUPDATE: line rewrites.
type updateTarget struct {
	kind  string // ph, slot, param or dep
	name  string
	field string // version or max, of a dep
}

func parseTarget(s string) (updateTarget, error) {
	kind, rest, _ := strings.Cut(s, ".")
	switch {
	case (kind == "ph" || kind == "slot" || kind == "param") && rest != "":
		return updateTarget{kind: kind, name: rest}, nil
	case kind == "dep":
		// A module name can hold a dot, so the field is what follows the last one.
		if i := strings.LastIndexByte(rest, '.'); i > 0 && (rest[i+1:] == "version" || rest[i+1:] == "max") {
			return updateTarget{kind: kind, name: rest[:i], field: rest[i+1:]}, nil
		}
		return updateTarget{}, fmt.Errorf("%q does not end in .version or .max", s)
	}
	return updateTarget{}, fmt.Errorf("%q is not ph.<name>, slot.<name>, param.<name>, dep.<name>.version or dep.<name>.max", s)
}

// report records one problem of the line being checked.
type report func(severity Severity, format string, args ...any)

// checkUpdate reports what is wrong with one line of a file that declares doc, and returns what it targets.
func checkUpdate(u autoupdate.Update, doc declared, say report) updateTarget {
	fail := func(format string, args ...any) { say(SeverityError, format, args...) }
	target, err := parseTarget(u.Target)
	if err != nil {
		fail("%v", err)
	} else if err := checkTarget(target, doc); err != nil {
		fail("%v", err)
	}
	if target.kind == "dep" {
		if u.UpdateDefault {
			fail("update_default= is for a list, not a #DEP:")
		}
		if u.Mode != "" {
			fail("mode= is for a list, not a #DEP:")
		}
		if u.Keep != 0 {
			fail("keep= is for a list, not a #DEP:")
		}
	}
	if u.Mode != "" && u.Mode != "latest" {
		fail("mode=%s is not latest", u.Mode)
	}
	checkSource(u, say)
	if target.kind == "slot" && u.Source != "dep" && perDistro(doc, target.name) {
		fail("#SLOT: %s has a line per distro, so only source=dep fills it", target.name)
	}
	if u.Source == "dep" && target.kind != "" {
		switch target.kind {
		case "ph":
			if err := checkProviders(target.name, doc); err != nil {
				fail("%v", err)
			}
		case "slot":
		default:
			fail("source=dep fills a #PH: list or a #SLOT:, so the target is ph.<name> or slot.<name>")
		}
	}
	return target
}

// checkTarget reports a target that names nothing in the file, or something that cannot be rewritten.
func checkTarget(t updateTarget, doc declared) error {
	sorted := func(header string, sort notation.Sort) error {
		if sort == "" {
			return fmt.Errorf("%s %s needs sort= to be updated", header, t.name)
		}
		return nil
	}
	switch t.kind {
	case "ph":
		lines := doc.axes[t.name]
		switch {
		case len(lines) == 0:
			return fmt.Errorf("there is no #PH: %s", t.name)
		case len(lines) > 1:
			return fmt.Errorf("#PH: %s is on %d lines, so it cannot be updated", t.name, len(lines))
		}
		return sorted("#PH:", lines[0].Sort)
	case "slot":
		lines := slotLines(doc, t.name)
		if len(lines) == 0 {
			return fmt.Errorf("there is no helper #SLOT: %s", t.name)
		}
		for _, slot := range lines {
			if err := checkSlot(slot); err != nil {
				return err
			}
		}
		return nil
	case "param":
		i := slices.IndexFunc(doc.params, func(p helperscript.Param) bool { return p.Name == t.name })
		if i < 0 {
			return fmt.Errorf("there is no #PARAM: %s", t.name)
		}
		if len(doc.params[i].Values) == 0 {
			return fmt.Errorf("#PARAM: %s has no values= to update", t.name)
		}
		return sorted("#PARAM:", doc.params[i].Sort)
	}
	var named []module.Dep
	for _, dep := range doc.deps {
		if dep.Name == t.name {
			named = append(named, dep)
		}
	}
	switch {
	case len(named) == 0:
		return fmt.Errorf("no #DEP: names %s", t.name)
	case len(named) > 1:
		return fmt.Errorf("%d #DEP: lines name %s, so it cannot be updated", len(named), t.name)
	case strings.Contains(named[0].NameVersion(), "{{"):
		return fmt.Errorf("#DEP: %s is filled from #PH:, so it cannot be updated", named[0].NameVersion())
	}
	return nil
}

// slotLines is each #SLOT: line of name: one, or one for each distro.
func slotLines(doc declared, name string) []mount.Decl {
	var out []mount.Decl
	for _, d := range doc.slots {
		if d.Name == name {
			out = append(out, d)
		}
	}
	return out
}

// perDistro reports whether name is a slot with a line for each distro.
func perDistro(doc declared, name string) bool {
	return slices.ContainsFunc(slotLines(doc, name), func(d mount.Decl) bool { return d.Distro != "" })
}

// checkSlot reports why the choices= of one #SLOT: line cannot be rewritten.
func checkSlot(slot mount.Decl) error {
	if len(slot.Choices) == 0 {
		return fmt.Errorf("#SLOT: %s has no choices= to update", slot.Name)
	}
	var names []string
	for _, choice := range slot.Choices {
		dep, err := module.ParseDep(slot.Short(choice))
		if err != nil {
			return err
		}
		if !slices.Contains(names, dep.Name) {
			names = append(names, dep.Name)
		}
	}
	if len(names) > 1 {
		return fmt.Errorf("#SLOT: %s names two modules, %s and %s, so it cannot be updated", slot.Name, names[0], names[1])
	}
	if slot.Sort == "" {
		return fmt.Errorf("#SLOT: %s needs sort= to be updated", slot.Name)
	}
	return nil
}

// checkProviders reports why source=dep cannot say which recipes give the values of axis name.
func checkProviders(name string, doc declared) error {
	token := "{{" + name + "}}"
	found := false
	for _, dep := range doc.deps {
		written := dep.NameVersion()
		if !strings.Contains(written, token) {
			continue
		}
		found = true
		switch {
		case strings.Contains(dep.Name, token) || !strings.Contains(dep.Version, token):
			return fmt.Errorf("%s is not in the last part of #DEP: %s", token, written)
		case strings.Contains(dep.Name, "{{"):
			return fmt.Errorf("#DEP: %s has a placeholder before its last part, so it names no recipes", written)
		case strings.Count(dep.Version, "{{") > 1:
			return fmt.Errorf("#DEP: %s has two placeholders in its last part", written)
		case doc.module == dep.Name || strings.HasPrefix(doc.module, dep.Name+"/"):
			return fmt.Errorf("#DEP: %s is this recipe, which cannot give its own versions", written)
		}
	}
	if !found {
		return fmt.Errorf("source=dep needs a #DEP: that holds %s", token)
	}
	return nil
}

// updateSources is the options each source needs, and those it takes besides.
var updateSources = map[string]struct{ needs, takes []string }{
	"conda":   {needs: []string{"query"}, takes: []string{"regex"}},
	"npm":     {needs: []string{"query"}, takes: []string{"regex"}},
	"pypi":    {needs: []string{"query"}, takes: []string{"regex"}},
	"github":  {needs: []string{"query"}, takes: []string{"regex"}},
	"git":     {needs: []string{"query"}, takes: []string{"regex"}},
	"docker":  {needs: []string{"query"}, takes: []string{"regex", "filter"}},
	"listing": {needs: []string{"query", "regex"}},
	"json":    {needs: []string{"query", "path"}, takes: []string{"regex"}},
	"xml":     {needs: []string{"query", "path"}, takes: []string{"regex"}},
	"dep":     {},
}

// checkSource reports a source= that is not known, and options that do not fit it.
func checkSource(u autoupdate.Update, say report) {
	fail := func(format string, args ...any) { say(SeverityError, format, args...) }
	if u.Source == "" {
		fail("source= is required")
		return
	}
	options, known := updateSources[u.Source]
	if !known {
		fail("source=%s is not a source", u.Source)
		return
	}
	for _, o := range []struct {
		name  string
		given bool
	}{{"query", u.Query != ""}, {"path", u.Path != ""}, {"regex", u.Regex != ""}, {"filter", len(u.Filter) > 0}} {
		needed := slices.Contains(options.needs, o.name)
		switch {
		case needed && !o.given:
			fail("source=%s needs %s=", u.Source, o.name)
		case o.given && !needed && !slices.Contains(options.takes, o.name):
			fail("source=%s takes no %s=", u.Source, o.name)
		}
	}
	if u.Query != "" {
		if err := checkQuery(u); err != nil {
			fail("%v", err)
		}
	}
	// These sources give names, where the others are searched through.
	names := slices.Contains([]string{"conda", "npm", "pypi", "github", "git", "docker"}, u.Source)
	switch {
	case u.Regex != "" && u.Source != "dep":
		rx, err := autoupdate.CompileRegex(u.Regex)
		if err != nil {
			fail("%v", err)
			return
		}
		anchored := strings.HasPrefix(rx.String(), "^") && strings.HasSuffix(rx.String(), "$")
		switch {
		case anchored:
		case rx.NumSubexp() == 0:
			fail("regex= has no group and is not anchored with ^ and $, so part of a name becomes the version")
		case names:
			say(SeverityWarning, "source=%s gives names, so anchor regex= with ^ and $", u.Source)
		}
	case u.Source == "github" || u.Source == "git" || u.Source == "docker":
		say(SeverityWarning, "source=%s has no regex=, so a name such as latest is a version", u.Source)
	}
}

// checkQuery reports a query= that its source cannot ask for.
func checkQuery(u autoupdate.Update) error {
	switch u.Source {
	case "conda":
		if channel, name, ok := strings.Cut(u.Query, "::"); !ok || channel == "" || name == "" {
			return fmt.Errorf("query=%s is not channel::name", u.Query)
		}
	case "github":
		if owner, repo, ok := strings.Cut(u.Query, "/"); !ok || owner == "" || repo == "" || strings.Contains(repo, "/") {
			return fmt.Errorf("query=%s is not owner/repo", u.Query)
		}
	case "pypi":
		if strings.Contains(u.Query, "/") {
			return fmt.Errorf("query=%s is not a project name", u.Query)
		}
	case "listing", "json", "xml":
		return checkURL(u.Query, "http", "https")
	case "git":
		// Only these: git reads other spellings as an option or as a command to run.
		return checkURL(u.Query, "http", "https", "ssh", "git")
	case "docker":
		if registry, _ := autoupdate.DockerImage(u.Query); len(u.Filter) > 0 && registry != "" {
			return fmt.Errorf("filter= is for Docker Hub, and query=%s is another registry", u.Query)
		}
	}
	return nil
}

func checkURL(raw string, schemes ...string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || !slices.Contains(schemes, parsed.Scheme) {
		return fmt.Errorf("query=%s is not a URL starting with %s://", raw, strings.Join(schemes, ":// or "))
	}
	return nil
}
