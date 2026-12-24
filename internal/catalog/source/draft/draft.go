// Package draft writes a recipe for a project from the files of its latest release.
package draft

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/condatainer/condatainer/internal/build/archive"
	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/catalog/source/autoupdate"
	"github.com/condatainer/condatainer/internal/catalog/source/upstream"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/utils"
)

var (
	// ErrProject reports a value that is not a project a draft is made from.
	ErrProject = errors.New("not a project link")
	// ErrVersion reports a release tag with no version in it.
	ErrVersion = errors.New("release tag has no version")
	// ErrExists reports a recipe that is already there.
	ErrExists = errors.New("recipe exists")
)

// Project is a repository on GitHub.
type Project struct {
	// Repo is its owner/name.
	Repo string
}

// ParseProject reads a project from its https:// link, or from a link to anything in it.
func ParseProject(arg string) (Project, error) {
	link, err := url.Parse(arg)
	if err != nil || link.Scheme != "https" && link.Scheme != "http" || strings.TrimPrefix(link.Host, "www.") != "github.com" {
		return Project{}, utils.Refuse(ErrProject, "source draft takes the link of a GitHub project, such as https://github.com/owner/name")
	}
	parts := strings.Split(strings.Trim(link.Path, "/"), "/")
	if len(parts) < 2 || parts[1] == "" {
		return Project{}, utils.Refuse(ErrProject, "%s names no project: https://github.com/owner/name", arg)
	}
	return Project{Repo: parts[0] + "/" + strings.TrimSuffix(parts[1], ".git")}, nil
}

// Name is the module name a project gives its recipe.
func (p Project) Name() string {
	_, name, _ := strings.Cut(p.Repo, "/")
	return strings.ToLower(name)
}

// Target is the path of the recipe called name for the folder dir: in its recipes folder when dir is the root of a source, else in dir itself.
func Target(dir, name string) (string, error) {
	if err := module.CheckName(name, false); err != nil {
		return "", err
	}
	if info, err := os.Stat(dir); err != nil {
		return "", err
	} else if !info.IsDir() {
		return "", fmt.Errorf("%s is not a folder", dir)
	}
	for _, sub := range []string{catalog.RecipesDir, catalog.HelpersDir} {
		if utils.DirExists(filepath.Join(dir, sub)) {
			dir = filepath.Join(dir, catalog.RecipesDir)
			break
		}
	}
	file := filepath.Join(dir, filepath.FromSlash(name)+"-template")
	if _, err := os.Lstat(file); err == nil {
		return "", utils.Refuse(ErrExists, "%s exists; remove it, or give another name with --name", file)
	}
	return file, nil
}

// Options are what the user chose for a draft.
type Options struct {
	// Name is the module name.
	Name string
	// Asset names the file to take, or one for each architecture. With none, the file names decide.
	Asset []string
	// Bin names the programs to have in bin. With none, all of them are there.
	Bin []string
	// Dir is the folder files are downloaded to.
	Dir string
	// Download fetches the file at url to path.
	Download func(ctx context.Context, a upstream.Asset, path string) error
}

// Draft is a recipe and what was found on the way to it.
type Draft struct {
	Text    string
	Version string
	Files   []File
	// Programs are the names the app has in bin.
	Programs []string
	// Renamed is the name in the archive of a program that takes the app's name, or empty.
	Renamed string
	// Warnings are what the manager has to look at.
	Warnings []string
}

// File is a file the recipe downloads for one architecture.
type File struct {
	Arch recipe.Arch
	Name string
}

// GitHub makes the recipe of a project from its latest release.
func GitHub(ctx context.Context, c *upstream.Client, p Project, opts Options) (Draft, error) {
	release, err := c.LatestRelease(ctx, p.Repo)
	var status *upstream.StatusError
	if errors.As(err, &status) && status.Code == 404 {
		return Draft{}, fmt.Errorf("%s is no public project with a release: %w", p.Repo, err)
	}
	if err != nil {
		return Draft{}, err
	}
	version, regex, err := versionOf(release.Tag)
	if err != nil {
		return Draft{}, err
	}
	files, err := choose(release.Assets, opts.Asset)
	if err != nil {
		return Draft{}, err
	}

	d := Draft{Version: version}
	first, err := d.take(ctx, files.first, opts)
	if err != nil {
		return Draft{}, err
	}
	taken := []accepted{first}
	other, err := d.takePartner(ctx, files, first, opts)
	if err != nil {
		return Draft{}, err
	}
	if other != nil {
		taken = append(taken, *other)
	}
	d.Programs, d.Renamed = first.Programs, first.Renamed

	r := archive.Recipe{
		Desc:       opts.Name + " {{version}}",
		URL:        "https://github.com/" + p.Repo,
		Target:     opts.Name + "/{{version}}",
		Versions:   []string{version},
		AutoUpdate: "ph.version source=github query=" + p.Repo + " regex=" + regex + " min=" + version,
		Step:       first.Layout.Script(appOf(opts.Name)),
	}
	if first.Layout.Kind == archive.Unknown {
		r.Step = "# TODO: the layout of the archive is not recognized. Check where this step puts its files.\n" +
			archive.Layout{Kind: archive.Prefix, Strip: 1}.Script(appOf(opts.Name))
		d.warn("the layout of %s is not recognized. Finish the unpack step in the recipe", first.file.Name)
	}
	if strings.Contains(version, ".") {
		r.Step = templated(r.Step, version)
	}
	for _, t := range taken {
		link := templated(t.file.URL, version)
		if left := archive.VersionOf(strings.ReplaceAll(filepath.Base(link), "{{version}}", "")); left != "" {
			d.warn("the link of %s has %s in it, which stays the same for every version", t.file.Name, left)
		}
		r.Inputs = append(r.Inputs, archive.Source{Arch: t.Arch, URL: link})
		d.Files = append(d.Files, File{Arch: t.Arch, Name: t.file.Name})
	}
	d.Text = r.Text()
	return d, nil
}

func (d *Draft) warn(format string, args ...any) {
	d.Warnings = append(d.Warnings, fmt.Sprintf(format, args...))
}

// accepted is a file that passed the inspection.
type accepted struct {
	archive.Found
	file candidate
}

// take downloads files in turn until one can be used. An archive whose layout is not recognized can.
func (d *Draft) take(ctx context.Context, files []candidate, opts Options) (accepted, error) {
	var problems []error
	for _, file := range files {
		found, err := inspect(ctx, file, opts)
		if err == nil {
			if found.Arch == "" {
				found.Arch = file.arch
				d.warn("%s does not say its CPU, so the recipe assumes %s", file.Name, file.arch)
			}
			return accepted{found, file}, nil
		}
		if !unusable(err) {
			return accepted{}, err
		}
		problems = append(problems, err)
	}
	return accepted{}, errors.Join(problems...)
}

// takePartner is the file of the other architecture that unpacks as first does, or nil with a warning.
func (d *Draft) takePartner(ctx context.Context, files choice, first accepted, opts Options) (*accepted, error) {
	other := recipe.ArchARM64
	if first.Arch == recipe.ArchARM64 {
		other = recipe.ArchAMD64
	}
	why := "the release has no file for it"
	for _, file := range files.partners(first.file) {
		found, err := inspect(ctx, file, opts)
		switch {
		case err != nil && !unusable(err) && !errors.Is(err, archive.ErrChoice) && !errors.Is(err, archive.ErrLayout):
			return nil, err
		case err != nil:
			why = err.Error()
		case !found.Layout.Equal(first.Layout):
			why = file.Name + " is laid out in another way"
		case found.Arch != "" && found.Arch != other:
			why = file.Name + " is for " + string(found.Arch)
		default:
			found.Arch = other
			return &accepted{found, file}, nil
		}
	}
	d.warn("no %s: %s", other, why)
	return nil, nil
}

// unusable reports whether err is about the file itself, so another build of the program may do.
func unusable(err error) bool {
	for _, kind := range []error{archive.ErrNotApp, archive.ErrType, archive.ErrSystem, archive.ErrCPU, archive.ErrMusl} {
		if errors.Is(err, kind) {
			return true
		}
	}
	return false
}

// inspect downloads one file, reads it and removes it. A layout that is not recognized is an answer.
func inspect(ctx context.Context, file candidate, opts Options) (archive.Found, error) {
	path := filepath.Join(opts.Dir, "download")
	defer os.Remove(path) //nolint:errcheck
	if err := opts.Download(ctx, file.Asset, path); err != nil {
		return archive.Found{}, fmt.Errorf("cannot download %s: %w", file.Name, err)
	}
	found, err := archive.Inspect(ctx, path, file.Name, appOf(opts.Name), opts.Bin...)
	if errors.Is(err, archive.ErrLayout) && len(opts.Bin) == 0 {
		return found, nil
	}
	return found, err
}

// appOf is the app a module name is for, its last part.
func appOf(name string) string { return name[strings.LastIndex(name, "/")+1:] }

var plainNumber = regexp.MustCompile(`\d+$`)

// versionOf is the version in a release tag, and the regex= that finds it in the tags of other releases.
func versionOf(tag string) (version, regex string, err error) {
	if version = archive.VersionOf(tag); version == "" {
		version = plainNumber.FindString(tag)
	}
	if version == "" {
		return "", "", utils.Refuse(ErrVersion, "the latest release is tagged %q, which has no version in it", tag)
	}
	for _, name := range []string{"@semver", "@version", "@int"} {
		rx, err := autoupdate.CompileRegex(name)
		if err != nil {
			return "", "", err
		}
		if m := rx.FindStringSubmatch(tag); m != nil && m[1] == version {
			return version, name, nil
		}
	}
	number := `\d+`
	if strings.Contains(version, ".") {
		number = `\d+(?:\.\d+)+[a-z]?\d*`
	}
	before, after, _ := strings.Cut(tag, version)
	return version, "^" + regexp.QuoteMeta(before) + "(" + number + ")" + regexp.QuoteMeta(after) + "$", nil
}

// templated puts {{version}} where text has version as a whole number, so 1.2 is not found in 11.2 or 1.2.5.
func templated(text, version string) string {
	rx := regexp.MustCompile(`(^|[^0-9.]|[^0-9]\.)` + regexp.QuoteMeta(version) + `($|\.?[^0-9.]|\.$)`)
	for {
		at := rx.FindStringSubmatchIndex(text)
		if at == nil {
			return text
		}
		text = text[:at[3]] + "{{version}}" + text[at[4]:]
	}
}
