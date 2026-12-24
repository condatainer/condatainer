package draft

import (
	"cmp"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/build/archive"
	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/catalog/source/upstream"
	"github.com/condatainer/condatainer/internal/utils"
)

var (
	// ErrNoFile reports a release with no file for Linux that is read.
	ErrNoFile = errors.New("release has no Linux archive or program")
	// ErrManyPrograms reports a release with several programs and nothing that says which one is meant.
	ErrManyPrograms = errors.New("release has several programs")
	// ErrAsset reports an asset that was named and cannot be used.
	ErrAsset = errors.New("asset cannot be used")
)

// candidate is one file of a release that may be the app for arch.
type candidate struct {
	upstream.Asset
	arch recipe.Arch
	name archive.Name
	// program is the file name with no CPU, system, C library or file type in it. Two files with one program are builds of the same thing.
	program string
	// pair is the file name with no CPU in it.
	pair string
}

var (
	cpuWord = regexp.MustCompile(`(?i)(^|[-_.])(amd64|x86[_-]64|x64|arm64v8|arm64|aarch64|armv8|linux64|64bit)($|[-_.])`)
	// buildWord is a word that says how or for what a program was built.
	buildWord = regexp.MustCompile(`(?i)(^|[-_.])(linux|unknown|musl|gnu|baseline)($|[-_.])`)
	// baseline marks a build for an old CPU, beside the usual one.
	baseline = regexp.MustCompile(`(?i)(^|[-_.])baseline($|[-_.])`)
	fileType = regexp.MustCompile(`(?i)\.(tar\.gz|tgz|tar\.xz|txz)$`)
	// extension is a file extension, and not the end of a version or a CPU as in app-1.2-linux-amd64.
	extension = regexp.MustCompile(`^\.(7z|[A-Za-z][A-Za-z0-9]*)$`)
)

// readable reports whether a file name is an archive that is read, or a program with no extension.
func readable(name string) bool {
	if fileType.MatchString(name) {
		return true
	}
	ext := path.Ext(name)
	return !extension.MatchString(ext) || archive.ReadName(strings.TrimPrefix(ext, ".")).Arch != ""
}

// without removes the words rx matches, each with one separator beside it.
func without(name string, rx *regexp.Regexp) string {
	for {
		at := rx.FindStringSubmatchIndex(name)
		if at == nil {
			return strings.Trim(name, "-_.")
		}
		// The separator before the word goes, and the one after it stays.
		name = name[:at[0]] + name[at[6]:]
	}
}

// candidates are the files of a release that may hold the app, by their names alone.
//   - A name that says its CPU wins over one that does not, and a CPU word that says little, such as linux64, counts only when no file has another.
//   - With no CPU in any name, every file is taken for amd64, and the program in it decides.
func candidates(assets []upstream.Asset) []candidate {
	var all []candidate
	for _, a := range assets {
		n := archive.ReadName(a.Name)
		if !readable(a.Name) || n.OtherSystem != "" || n.OtherCPU != "" {
			continue
		}
		pair := without(a.Name, cpuWord)
		all = append(all, candidate{Asset: a, arch: n.Arch, name: n, pair: pair, program: without(fileType.ReplaceAllString(pair, ""), buildWord)})
	}
	keep := func(want func(candidate) bool) {
		if some := slices.DeleteFunc(slices.Clone(all), func(c candidate) bool { return !want(c) }); len(some) > 0 {
			all = some
		}
	}
	keep(func(c candidate) bool { return c.arch != "" })
	keep(func(c candidate) bool { return !c.name.WeakArch })
	keep(func(c candidate) bool { return c.name.Linux })
	for i := range all {
		if all[i].arch == "" {
			all[i].arch = recipe.ArchAMD64
		}
	}
	return all
}

// inOrder sorts the builds of one program: a bare one, then .tar.gz, then .tar.xz.
//   - muslFirst puts every musl build before the others, and it puts them last when false.
//   - A build for an old CPU comes after all of them.
func inOrder(files []candidate, muslFirst bool) []candidate {
	rank := func(c candidate) int {
		r := 0
		if c.name.Musl != muslFirst {
			r += 10
		}
		if baseline.MatchString(c.Name) {
			r += 100
		}
		switch t := strings.ToLower(fileType.FindString(c.Name)); t {
		case "":
		case ".tar.gz", ".tgz":
			r++
		default:
			r += 2
		}
		return r
	}
	slices.SortStableFunc(files, func(a, b candidate) int { return cmp.Compare(rank(a), rank(b)) })
	return files
}

// choice is the order in which files are tried, for the first architecture and for the other.
type choice struct {
	first []candidate
	// others are the files of the other architecture that may go with one of first.
	others    []candidate
	muslFirst bool
}

// choose decides which files are tried. asset names a file for one architecture or one for each, and may be empty.
//   - muslFirst tries a musl build first, since a self-contained one runs anywhere.
func choose(assets []upstream.Asset, asset []string, muslFirst bool) (choice, error) {
	all := candidates(assets)
	if len(asset) > 0 {
		c, err := named(assets, all, asset)
		c.muslFirst = muslFirst
		return c, err
	}
	if len(all) == 0 {
		return choice{}, utils.Refuse(ErrNoFile, "the release has no Linux .tar.gz, .tar.xz or program. Its files are:\n%s", list(assets))
	}
	arch := recipe.ArchAMD64
	of := func(arch recipe.Arch) (files []candidate) {
		for _, c := range all {
			if c.arch == arch {
				files = append(files, c)
			}
		}
		return files
	}
	first, others := of(recipe.ArchAMD64), of(recipe.ArchARM64)
	if len(first) == 0 {
		arch, first, others = recipe.ArchARM64, others, nil
	}
	for _, c := range first {
		if c.program != first[0].program {
			names := make([]upstream.Asset, len(first))
			for i, c := range first {
				names[i] = c.Asset
			}
			return choice{}, utils.Refuse(ErrManyPrograms, "the release has several programs for %s. Name one with --asset:\n%s", arch, list(names))
		}
	}
	return choice{first: inOrder(first, muslFirst), others: others, muslFirst: muslFirst}, nil
}

// named is the choice for the files --asset names: one, whose pair is looked for, or one for each architecture.
func named(assets []upstream.Asset, all []candidate, asset []string) (choice, error) {
	var picked []candidate
	for _, want := range asset {
		i := slices.IndexFunc(assets, func(a upstream.Asset) bool { return a.Name == want })
		if i < 0 {
			return choice{}, utils.Refuse(ErrAsset, "the release has no file %s. Its files are:\n%s", want, list(assets))
		}
		n := archive.ReadName(want)
		if n.Arch == "" {
			n.Arch = recipe.ArchAMD64
		}
		if len(picked) > 0 && picked[0].arch == n.Arch {
			return choice{}, utils.Refuse(ErrAsset, "%s and %s are both for %s; --asset takes one file for each architecture", picked[0].Name, want, n.Arch)
		}
		pair := without(want, cpuWord)
		picked = append(picked, candidate{Asset: assets[i], arch: n.Arch, name: n, pair: pair, program: without(fileType.ReplaceAllString(pair, ""), buildWord)})
	}
	if len(picked) > 2 {
		return choice{}, utils.Refuse(ErrAsset, "--asset takes one file for each architecture")
	}
	c := choice{first: picked[:1]}
	if len(picked) == 2 {
		if picked[0].arch == recipe.ArchARM64 {
			slices.Reverse(picked)
		}
		// The second was named for the first, whatever their names say.
		picked[1].pair = picked[0].pair
		return choice{first: picked[:1], others: picked[1:]}, nil
	}
	for _, other := range all {
		if other.arch != picked[0].arch {
			c.others = append(c.others, other)
		}
	}
	return c, nil
}

// partners are the files of the other architecture to try with taken: the one whose name differs only in the CPU, then other builds of the same program.
func (c choice) partners(taken candidate) []candidate {
	var pair, same []candidate
	for _, other := range c.others {
		switch {
		case other.pair == taken.pair:
			pair = append(pair, other)
		case other.program == taken.program:
			same = append(same, other)
		}
	}
	return append(pair, inOrder(same, c.muslFirst)...)
}

func list(assets []upstream.Asset) string {
	if len(assets) == 0 {
		return "  none"
	}
	names := make([]string, len(assets))
	for i, a := range assets {
		names[i] = fmt.Sprintf("  %s", a.Name)
	}
	return strings.Join(names, "\n")
}
