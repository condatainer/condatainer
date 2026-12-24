package archive

import (
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/condatainer/condatainer/internal/utils"
)

// Kind is one of the layouts that are recognized.
type Kind int

const (
	// Unknown is every other layout.
	Unknown Kind = iota
	// Bare is a program that is not in an archive.
	Bare
	// Prefix is an archive with a bin folder at the top.
	Prefix
	// Single is an archive with one program, and no other file but text.
	Single
	// Folder is an archive with programs at the top, beside what they need. All of it goes to bin.
	Folder
	// Linked is a Folder archive kept out of bin, with a link there to each program chosen.
	Linked
)

// Layout says how a file is unpacked.
type Layout struct {
	Kind Kind
	// Strip is how many leading folders are taken off each path of the archive.
	Strip int
	// Member is the one path unpacked of a Single archive. A * stands for the top folder, since its name often holds the version and the CPU.
	Member string
	// Rename reports that the one program of a Single archive takes the app's name, since its own holds the CPU. Member then has a * for the CPU.
	Rename bool
	// Links are the programs a Linked archive has in bin, sorted.
	Links []string
}

// Equal reports whether two files take the same step.
func (l Layout) Equal(o Layout) bool {
	return l.Kind == o.Kind && l.Strip == o.Strip && l.Member == o.Member && l.Rename == o.Rename && slices.Equal(l.Links, o.Links)
}

// Input is the name of the #INPUT: line the unpack step reads.
const Input = "pkg"

// Script is the shell step that unpacks the file for app, which follows the character rule of a name's part. It is empty for Unknown.
func (l Layout) Script(app string) string {
	const (
		input  = `"$CNT_BUILD_INPUT_` + Input + `"`
		prefix = `$CNT_BUILD_PREFIX`
	)
	tar := func(folder string) string {
		line := `tar -xf ` + input + ` -C "` + prefix + folder + `"`
		if l.Strip > 0 {
			line += ` --strip-components=` + strconv.Itoa(l.Strip)
		}
		return line + " --no-same-owner"
	}
	switch l.Kind {
	case Bare:
		return `mkdir -p "` + prefix + `/bin"` + "\n" +
			`install -m 755 ` + input + ` "` + prefix + `/bin/` + app + `"` + "\n"
	case Prefix:
		return tar("") + "\n"
	case Single:
		line, note := tar("/bin"), ""
		if l.Rename {
			// The new name is the whole path, so there is no folder to strip.
			line = `tar -xf ` + input + ` -C "` + prefix + `/bin" --no-same-owner --transform='s|.*|` + app + `|'`
			note = "# The program's own name holds the CPU, so it is renamed to " + app + ".\n"
		}
		if strings.Contains(l.Member, "*") {
			line += " --wildcards --no-wildcards-match-slash"
		}
		return note + `mkdir -p "` + prefix + `/bin"` + "\n" + line + " " + utils.ShellWord(l.Member) + "\n"
	case Folder:
		return `mkdir -p "` + prefix + `/bin"` + "\n" + tar("/bin") + "\n"
	case Linked:
		links, sep := make([]string, len(l.Links)), " "
		for i, name := range l.Links {
			links[i] = utils.ShellWord("../lib/" + app + "/" + name)
		}
		if len(links) > 2 {
			sep = " \\\n    "
		}
		return `mkdir -p "` + prefix + `/lib/` + app + `" "` + prefix + `/bin"` + "\n" +
			tar("/lib/"+app) + "\n" +
			`ln -s ` + strings.Join(links, sep) + sep + `"` + prefix + `/bin/"` + "\n"
	}
	return ""
}

// entry is one file or link of an archive.
type entry struct {
	// name is the path with no leading ./ in it.
	name       string
	executable bool
	// link is the path a symbolic or a hard link leads to, and empty for a file.
	link    string
	program program
}

// listing is the content of an archive. Folders are left out.
type listing struct {
	entries map[string]entry
	// dotted reports that every path is written with a leading ./, which tar counts as a folder.
	dotted bool
}

// file follows the links from name to a file of the archive.
func (l listing) file(name string) (entry, bool) {
	for range 8 {
		e, ok := l.entries[name]
		if !ok || e.link == "" {
			return e, ok
		}
		name = e.link
	}
	return entry{}, false
}

// isLibrary reports whether a file name is a shared library's. A .node file is one that Node loads.
func isLibrary(base string) bool {
	return strings.HasSuffix(base, ".so") || strings.Contains(base, ".so.") || strings.HasSuffix(base, ".node")
}

// runnable is the program name leads to. A shared library with its execute bit set is not one.
func (l listing) runnable(name string) (entry, bool) {
	e, ok := l.file(name)
	base := path.Base(name)
	if !ok || !e.executable || isLibrary(base) {
		return entry{}, false
	}
	return e, e.program.kind != kindText && e.program.kind != kindData
}

// top is the folder that holds everything, with a / after it. It is empty when there is none, or when the folder is bin itself.
func (l listing) top() string {
	var top string
	for name := range l.entries {
		first, _, nested := strings.Cut(name, "/")
		if !nested || first == "bin" || top != "" && top != first+"/" {
			return ""
		}
		top = first + "/"
	}
	return top
}

// layout is the first layout that fits, and the programs it puts in bin, by name. bin holds the programs the user chose, and none is all of them.
func (l listing) layout(app string, bin []string) (Layout, map[string]entry, error) {
	top := l.top()
	strip := strings.Count(top, "/")
	if l.dotted {
		strip++
	}

	programs := map[string]entry{}
	for name := range l.entries {
		if base, ok := strings.CutPrefix(name, top+"bin/"); ok && !strings.Contains(base, "/") {
			if e, ok := l.runnable(name); ok {
				programs[base] = e
			}
		}
	}
	if len(programs) > 0 {
		if len(bin) > 0 {
			return Layout{}, nil, utils.Refuse(ErrChoice, "it has its own bin folder, which is kept whole, so --bin cannot be used")
		}
		return Layout{Kind: Prefix, Strip: strip}, programs, nil
	}

	if e, ok := l.single(app); ok {
		inner := strings.TrimPrefix(e.name, top)
		member := inner
		if top != "" {
			member = "*/" + inner
		}
		if l.dotted {
			member = "./" + member
		}
		if !strings.ContainsAny(inner, "*?[\\\n") && !strings.HasPrefix(member, "-") {
			layout := Layout{Kind: Single, Strip: strip + strings.Count(inner, "/"), Member: member}
			name := path.Base(inner)
			if starred := path.Join(path.Dir(member), starCPU(name)); starCPU(name) != name && l.matching(starred) == 1 {
				if l.dotted {
					starred = "./" + starred
				}
				layout, name = Layout{Kind: Single, Member: starred, Rename: true}, app
			}
			programs := map[string]entry{name: e}
			_, err := choose(programs, bin)
			return layout, programs, err
		}
	}

	programs = l.beside(top, append([]string{app}, bin...))
	switch {
	case len(programs) == 0:
		return Layout{}, nil, ErrLayout
	case len(bin) == 0:
		return Layout{Kind: Folder, Strip: strip}, programs, nil
	}
	chosen, err := choose(programs, bin)
	return Layout{Kind: Linked, Strip: strip, Links: slices.Sorted(maps.Keys(chosen))}, chosen, err
}

// matches reports whether base is the program want names, or fits it as a pattern such as cursor*.
func matches(want, base string) bool {
	ok, err := path.Match(want, base)
	return want == base || err == nil && ok
}

// choose is the programs bin names, by name or by pattern. Each entry of bin has at least one.
func choose(programs map[string]entry, bin []string) (map[string]entry, error) {
	chosen := map[string]entry{}
	for _, want := range bin {
		found := false
		for base, e := range programs {
			if matches(want, base) {
				chosen[base], found = e, true
			}
		}
		if !found {
			return nil, utils.Refuse(ErrChoice, "it has no program %s; it has %s", want, strings.Join(slices.Sorted(maps.Keys(programs)), ", "))
		}
	}
	return chosen, nil
}

// starCPU is a file name with a * for each word that names a CPU.
func starCPU(name string) string {
	lower := strings.ToLower(name)
	at := word.FindAllStringIndex(lower, -1)
	for _, w := range slices.Backward(at) {
		if _, cpu := archWords[lower[w[0]:w[1]]]; cpu || slices.Contains(weakArchWords, lower[w[0]:w[1]]) {
			name = name[:w[0]] + "*" + name[w[1]:]
		}
	}
	return name
}

// matching is how many files pattern fits.
func (l listing) matching(pattern string) int {
	n := 0
	for name := range l.entries {
		if ok, err := path.Match(pattern, name); ok && err == nil {
			n++
		}
	}
	return n
}

// beside is every program directly in the folder top, by name.
//   - One that cannot run in a Linux root is left out, unless named holds it or no other is there. The caller then reports why it cannot.
//   - With scripts alone, named must hold one, since a source archive holds scripts too.
func (l listing) beside(top string, named []string) map[string]entry {
	good, bad := map[string]entry{}, map[string]entry{}
	sure := false
	for name := range l.entries {
		base, ok := strings.CutPrefix(name, top)
		if !ok || strings.ContainsAny(base, "/\n") {
			continue
		}
		e, ok := l.runnable(name)
		switch {
		case !ok:
		case e.program.err != nil && !slices.Contains(named, base):
			bad[base] = e
		default:
			good[base] = e
			sure = sure || e.program.kind != kindScript ||
				slices.ContainsFunc(named, func(want string) bool { return matches(want, base) })
		}
	}
	if len(good) == 0 {
		return bad
	}
	if !sure {
		return nil
	}
	return good
}

// single is the one program of an archive that holds nothing else but text. A script counts only when it has the app's name, since a source archive can hold one too.
func (l listing) single(app string) (entry, bool) {
	var found entry
	for name, e := range l.entries {
		_, runs := l.runnable(name)
		switch {
		case e.link != "":
			return entry{}, false
		case runs && found.name == "":
			found = e
		case runs, e.program.kind != kindText && e.program.kind != kindScript:
			return entry{}, false
		}
	}
	if found.program.kind == kindScript && path.Base(found.name) != app {
		return entry{}, false
	}
	return found, found.name != ""
}
