package source

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/utils"
)

// Formatted is what a format run read and changed.
type Formatted struct {
	Checked  int       // the build recipes and helpers read
	Changed  []string  // the files that were, or with check would be, rewritten, as a finding names a file
	Findings []Finding // one per file left as it is because its header cannot be read
}

// Format lays out the header block of each build recipe and helper the paths name, and writes the files that change.
//   - With check nothing is written. Changed lists what would be.
//   - A run script has no layout, so kind run is refused.
//   - A file with a header that cannot be read is left as it is, with a warning that names the file.
func Format(paths []string, kind Kind, check bool) (Formatted, error) {
	if kind == KindRun {
		return Formatted{}, fmt.Errorf("%w: a run script has no layout to format", ErrKind)
	}
	files, err := collect(paths, kind, []Kind{KindBuild, KindHelper})
	if err != nil {
		return Formatted{}, err
	}
	var out Formatted
	for _, f := range files {
		out.Checked++
		text, err := os.ReadFile(f.path)
		if err != nil {
			return Formatted{}, err
		}
		laid, found, err := layout(f.kind, text)
		if err != nil {
			return Formatted{}, fmt.Errorf("%s: %w", f.display, err)
		}
		for _, w := range found {
			w.File = f.display
			out.Findings = append(out.Findings, w)
		}
		if bytes.Equal(laid, text) {
			continue
		}
		out.Changed = append(out.Changed, f.display)
		if !check {
			if err := rewrite(f.path, text, laid); err != nil {
				return Formatted{}, fmt.Errorf("%s: %w", f.display, err)
			}
		}
	}
	return out, nil
}

// group is one run of lines between blank lines, and the keys it holds.
type group struct {
	keys []string
	// asWritten keeps the lines of all its keys in the order written. Otherwise a key's lines are together, in the order of keys.
	asWritten bool
}

// The groups of a build recipe, in order. A native directive is a key of its own, so each scheduler is a group.
var buildGroups = []group{
	{keys: []string{"#MIN_VERSION", "#DESC", "#URL", "#TYPE", "#TARGET"}},
	{keys: []string{"#LICENSE", "#REDISTRIBUTE"}},
	{keys: []string{"#PH", "#VAR"}},
	{keys: []string{"#DEP", "#INPUT"}},
	{keys: []string{"#ENV"}},
	{keys: []string{"#NCPU", "#MEM", "#TIME", "#GPU"}},
	{keys: []string{"#SBATCH"}}, {keys: []string{"#PBS"}}, {keys: []string{"#BSUB"}},
	{keys: []string{"#TEST"}},
	{keys: []string{"#AUTOUPDATE"}},
}

// The groups of a helper, in order.
var helperGroups = []group{
	{keys: []string{"#MIN_VERSION", "#DESC", "#URL_MODE"}},
	{keys: []string{"#NCPU", "#MEM", "#TIME", "#GPU", "#SINGLETON"}},
	{keys: []string{"#SBATCH"}}, {keys: []string{"#PBS"}}, {keys: []string{"#BSUB"}},
	{keys: []string{"#DEP", "#SLOT"}, asWritten: true},
	{keys: []string{"#ENV_REQUIRED", "#ENV_PACKAGE", "#ENV_VAR"}},
	{keys: []string{"#BIND"}},
	{keys: []string{"#PARAM"}},
	{keys: []string{"#AUTOUPDATE"}},
}

// nativeKeys are the schedulers' own directives, which are not `#KEY:` headers.
var nativeKeys = []string{"#SBATCH", "#PBS", "#BSUB"}

// options is the order of the options of a header, after its first word.
type options map[string][]string

// updateOptions goes from where a line looks, to how it picks values, to what it keeps. Build recipes and helpers share it.
var updateOptions = []string{"source", "query", "filter", "path", "regex", "min", "max", "keep", "mode", "update_default"}

var buildOptions = options{
	"#AUTOUPDATE": updateOptions,
	"#DEP":        {"min", "max"},
	"#ENV":        {"value", "desc"},
	"#INPUT":      {"arch", "url", "prompt"},
	"#PH":         {"arch", "default", "sort", "values"},
	"#VAR":        {"value"},
}

var helperOptions = options{
	"#AUTOUPDATE":  updateOptions,
	"#DEP":         {"min", "max", "type", "optional"},
	"#ENV_PACKAGE": {"min", "max", "pin", "prompt"},
	"#ENV_VAR":     {"value", "desc"},
	"#PARAM":       {"export", "optional", "desc", "default", "sort", "values"},
	"#SLOT":        {"distro", "env", "bin", "min", "max", "type", "optional", "desc", "default", "sort", "choices"},
}

// listOption names the option that holds the list of a header, and wrapAfter the option a header with a list breaks after.
//   - A header breaks only when it has both, and then the list and what follows it go on line 2.
//   - A header with a list and a note puts the note on a line of its own, whether it breaks or not.
var (
	listOption = map[string]string{"#PH": "values", "#PARAM": "values", "#SLOT": "choices"}
	wrapAfter  = map[string]string{"#PARAM": "desc", "#SLOT": "desc"}
)

// item is a line of the block that is laid out: a header, or a native directive.
type item struct {
	key      string
	comments []string // the comment lines above it, which move with it
	lines    []string // as they are written out
	d        *decl    // a header laid out from its words, whose lines come from its run
}

// decl is a declaration header cut into its words, which are in the order of its table.
type decl struct {
	lead  string   // the indent, the key and the colon
	words []string // the first word is the name
	pad   []string // pad[i] comes before words[i]
	note  string   // from its `##`, or ""
	brk   int      // the last word of line 1, or -1 for one line
	// ownNote puts the note on a line of its own, since after a long list it could not be seen.
	ownNote bool
}

// layout returns text with its header block in the style of kind, and the reasons it left the file alone.
//   - It returns text itself when there is nothing to lay out or the block cannot be laid out safely.
//   - An error means the result did not read back the same, which is a bug.
func layout(kind Kind, text []byte) ([]byte, []Finding, error) {
	crlf := bytes.Contains(text, []byte("\r\n"))
	lines := strings.Split(strings.ReplaceAll(string(text), "\r\n", "\n"), "\n")

	groups, opts := buildGroups, buildOptions
	if kind == KindHelper {
		groups, opts = helperGroups, helperOptions
	}

	end := notation.HeaderEnd(lines)
	first := 0
	if len(lines) > 0 && strings.HasPrefix(lines[0], "#!") {
		first = 1
	}
	var items []item
	var preamble, pending []string // the comments at the top, and the ones waiting for the next item
	blankAt, last := 0, -1         // where the last blank line before the first item cut pending, and the line after the last item
	headers := map[int]notation.Layout{}
	for _, h := range notation.Layouts(lines) {
		headers[h.First] = h
	}
	for i := first; i < end; i++ {
		var it item
		line := strings.TrimSpace(lines[i])
		if h, ok := headers[i]; ok {
			if h.Err != nil {
				return text, []Finding{{Severity: SeverityWarning, Message: "the header cannot be read"}}, nil
			}
			it = parseHeader(h, opts)
			i = h.Last
		} else if key := native(line); key != "" {
			it = item{key: key, lines: []string{lines[i]}}
		} else if line == "" {
			if len(items) == 0 {
				blankAt = len(pending)
			}
			continue
		} else {
			pending = append(pending, lines[i])
			continue
		}
		// Comments set off from the first item by a blank line are the file's, and stay at the top.
		if len(items) == 0 {
			preamble, pending = pending[:blankAt], pending[blankAt:]
		}
		it.comments, pending = pending, nil
		items = append(items, it)
		last = i + 1
	}
	if len(items) == 0 {
		return text, nil, nil
	}

	out := append(slices.Clone(lines[:first]), preamble...)
	var placed int
	for _, g := range groups {
		picked := pick(items, g)
		placed += len(picked)
		layRuns(picked)
		out = appendGroup(out, picked)
	}
	var unknown []item
	for _, it := range items {
		if !slices.ContainsFunc(groups, func(g group) bool { return slices.Contains(g.keys, it.key) }) {
			unknown = append(unknown, it)
		}
	}
	if len(unknown)+placed != len(items) {
		return text, nil, fmt.Errorf("format placed %d of %d lines", placed+len(unknown), len(items))
	}
	out = appendGroup(out, unknown)

	tail := lines[last:]
	for len(tail) > 0 && strings.TrimSpace(tail[0]) == "" {
		tail = tail[1:]
	}
	if len(tail) > 0 {
		out = append(out, "")
	}
	out = append(out, tail...)
	if out[len(out)-1] != "" {
		out = append(out, "")
	}

	res := strings.Join(out, "\n")
	if crlf {
		res = strings.ReplaceAll(res, "\n", "\r\n")
	}
	if err := sameContent(text, []byte(res)); err != nil {
		return text, nil, err
	}
	return []byte(res), nil, nil
}

// native is the scheduler key a directive line starts with, or "".
func native(line string) string {
	for _, k := range nativeKeys {
		if line == k || strings.HasPrefix(line, k+" ") || strings.HasPrefix(line, k+"\t") {
			return k
		}
	}
	return ""
}

// pick is the items of group g in the order the group lays them out.
func pick(items []item, g group) []item {
	var out []item
	if g.asWritten {
		for _, it := range items {
			if slices.Contains(g.keys, it.key) {
				out = append(out, it)
			}
		}
		return out
	}
	for _, k := range g.keys {
		for _, it := range items {
			if it.key == k {
				out = append(out, it)
			}
		}
	}
	return out
}

// appendGroup adds a group's lines, set off from what comes before by one blank line.
func appendGroup(out []string, g []item) []string {
	if len(g) == 0 {
		return out
	}
	if len(out) > 0 && out[len(out)-1] != "" && !strings.HasPrefix(out[len(out)-1], "#!") {
		out = append(out, "")
	}
	for _, it := range g {
		out = append(out, it.comments...)
		out = append(out, it.lines...)
	}
	return out
}

// parseHeader cuts a header into the words of its table, in its order. A header with no table, or whose words cannot be cut, is one line as written.
func parseHeader(h notation.Layout, opts options) item {
	as := item{key: h.Key, lines: []string{h.Lead + h.Rest}}
	table, ok := opts[h.Key]
	if !ok {
		return as
	}
	words, pad, note, err := notation.Pieces(h.Rest)
	if err != nil || len(words) == 0 {
		return as
	}
	rank := func(w string) int {
		name, _, found := strings.Cut(w, "=")
		if i := slices.Index(table, name); found && i >= 0 {
			return i
		}
		return len(table)
	}
	rest := slices.Clone(words[1:])
	sort.SliceStable(rest, func(i, j int) bool { return rank(rest[i]) < rank(rest[j]) })
	d := &decl{lead: h.Lead, words: append(words[:1:1], rest...), pad: pad, note: note, brk: -1}

	desc, list := -1, false
	for i, w := range d.words[1:] {
		switch name, _, _ := strings.Cut(w, "="); {
		case name == listOption[h.Key]:
			list = true
		case name == wrapAfter[h.Key]:
			desc = i + 1
		}
	}
	if list && desc >= 0 && desc < len(d.words)-1 {
		d.brk = desc
	}
	d.ownNote = list && note != ""
	as.d = d
	return as
}

// layRuns lays out the lines of each run of headers of one key that are next to each other.
func layRuns(items []item) {
	for i := 0; i < len(items); {
		j := i + 1
		for j < len(items) && items[j].key == items[i].key {
			j++
		}
		if items[i].d != nil {
			layRun(items[i:j])
		}
		i = j
	}
}

// layRun lays out a run so that its options start in one column.
//   - The blanks between the name and the first option are the ones that line them up. The other blanks stay.
//   - A header that breaks has its second line start under the name, and is in the run like the rest.
func layRun(run []item) {
	name := func(d *decl) int { return len(d.lead) + len(d.pad[0]) + len(d.words[0]) }
	col := 0
	for _, it := range run {
		if len(it.d.words) > 1 {
			col = max(col, name(it.d))
		}
	}
	for i := range run {
		d := run[i].d
		if len(d.words) > 1 {
			d.pad[1] = strings.Repeat(" ", col-name(d)+1)
		}
		run[i].lines = d.body()
	}
}

// body is the lines of a header with its note: two blanks after the last line, or a line of its own.
func (d *decl) body() []string {
	join := func(from, to int) string {
		var b strings.Builder
		for i := from; i < to; i++ {
			if i > from || from == 0 {
				b.WriteString(d.pad[i])
			}
			b.WriteString(d.words[i])
		}
		return b.String()
	}
	// A line after the first starts under the name, which is where the first word sits on line 1.
	indent := "#" + strings.Repeat(" ", len(d.lead)+len(d.pad[0])-1)
	lines := []string{d.lead + join(0, len(d.words))}
	if d.brk >= 0 {
		lines = []string{d.lead + join(0, d.brk+1) + " \\", indent + join(d.brk+1, len(d.words))}
	}
	switch {
	case d.ownNote:
		lines[len(lines)-1] += " \\"
		lines = append(lines, indent+d.note)
	case d.note != "":
		lines[len(lines)-1] += "  " + d.note
	}
	return lines
}

// sameContent reports an error when the header lines of two texts differ in more than layout.
//   - A key keeps its lines in order, and a line keeps its words and its note.
func sameContent(before, after []byte) error {
	if !maps.EqualFunc(contentOf(before), contentOf(after), slices.Equal) {
		return errors.New("format changed what the headers say")
	}
	return nil
}

// contentOf is each key's lines in written order, each as its sorted words and its note.
func contentOf(text []byte) map[string][]string {
	out := map[string][]string{}
	for _, a := range notation.Scan(text) {
		words := strings.Fields(a.Value)
		slices.Sort(words)
		out[a.Key] = append(out[a.Key], strings.Join(words, " ")+" ## "+a.Note)
	}
	lines := strings.Split(strings.ReplaceAll(string(text), "\r\n", "\n"), "\n")
	covered := map[int]bool{}
	for _, h := range notation.Layouts(lines) {
		for i := h.First; i <= h.Last; i++ {
			covered[i] = true
		}
	}
	for i, line := range lines[:notation.HeaderEnd(lines)] {
		line = strings.TrimSpace(line)
		switch key := native(line); {
		case key != "":
			out[key] = append(out[key], line)
		case line != "" && !covered[i] && !strings.HasPrefix(line, "#!"):
			out["comment"] = append(out["comment"], line)
		}
	}
	slices.Sort(out["comment"])
	return out
}

// errEdited reports a file that changed after it was read, so what was worked out for it is not written over the change.
var errEdited = errors.New("the file was changed in the meantime; run the command again")

// rewrite changes the file at path from before to after, keeping its mode.
//   - A file that no longer holds before is left as it is, with errEdited.
//   - A symlink stays, and the file it names is changed.
func rewrite(path string, before, after []byte) error {
	return utils.UpdateFile(path, fs.ModePerm, func(now []byte) ([]byte, error) {
		if !bytes.Equal(now, before) {
			return nil, errEdited
		}
		return after, nil
	})
}
