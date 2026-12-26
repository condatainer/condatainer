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
	"slices"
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

// Project is a repository on GitHub, GitLab, Codeberg or Gitea, or an npm package.
type Project struct {
	// Host is the server of a repository, such as github.com, and Repo its owner/name there. A package has neither.
	Host, Repo string
	// Package is the name of an npm package.
	Package string
}

// packageName is the name of an npm package, with its scope.
var packageName = regexp.MustCompile(`^(@[a-z0-9~-][a-z0-9._~-]*/)?[a-zA-Z0-9~-][a-zA-Z0-9._~-]*$`)

// ParseProject reads a project from npm:<package>, or from the https:// link of a project or of anything in it.
func ParseProject(arg string) (Project, error) {
	if name, ok := strings.CutPrefix(arg, "npm:"); ok {
		if !packageName.MatchString(name) {
			return Project{}, utils.Refuse(ErrProject, "%q is not the name of an npm package, such as npm:esbuild or npm:@openai/codex", name)
		}
		return Project{Package: name}, nil
	}
	refused := utils.Refuse(ErrProject, "%q is not a project: give the https:// link of one on GitHub, GitLab, Codeberg or Gitea, or npm:package", arg)
	link, err := url.Parse(arg)
	if err != nil || link.Scheme != "https" && link.Scheme != "http" {
		return Project{}, refused
	}
	parts := strings.Split(strings.Trim(link.Path, "/"), "/")
	switch host := strings.TrimPrefix(link.Host, "www."); host {
	case "github.com", "gitlab.com", "codeberg.org", "gitea.com":
		// On GitLab a project may be in groups of groups, and a page in it comes after /-/.
		if host != "gitlab.com" {
			parts = parts[:min(2, len(parts))]
		} else if page := slices.Index(parts, "-"); page >= 0 {
			parts = parts[:page]
		}
		if len(parts) < 2 {
			return Project{}, utils.Refuse(ErrProject, "%s is not a project link, such as https://%s/owner/name", arg, host)
		}
		return Project{Host: host, Repo: strings.TrimSuffix(strings.Join(parts, "/"), ".git")}, nil
	case "npmjs.com":
		if parts[0] != "package" {
			return Project{}, refused
		}
		parts = parts[1:]
	case "registry.npmjs.org":
	default:
		return Project{}, refused
	}
	name := ""
	if len(parts) > 0 {
		name = parts[0]
	}
	if strings.HasPrefix(name, "@") && len(parts) > 1 {
		name += "/" + parts[1]
	}
	if !packageName.MatchString(name) {
		return Project{}, utils.Refuse(ErrProject, "%s is not the link of an npm package", arg)
	}
	return Project{Package: name}, nil
}

// Name is the module name a project gives its recipe.
func (p Project) Name() string {
	full := p.Repo + p.Package
	return strings.ToLower(full[strings.LastIndex(full, "/")+1:])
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

// Make makes the recipe of a project from its latest release.
func Make(ctx context.Context, c *upstream.Client, p Project, opts Options) (Draft, error) {
	if p.Package != "" {
		return npm(ctx, c, p.Package, opts)
	}
	return repository(ctx, c, p, opts)
}

// release is what a host says about the newest release of a project.
type release struct {
	version string
	// url is the project's page, and update its #AUTOUPDATE: line.
	url, update string
	files       choice
}

// repository makes the recipe of a repository.
func repository(ctx context.Context, c *upstream.Client, p Project, opts Options) (Draft, error) {
	page := "https://" + p.Host + "/" + p.Repo
	latest, err := c.LatestRelease(ctx, p.Host, p.Repo)
	if notFound(err) {
		return Draft{}, fmt.Errorf("%s is not a public project, or has no release: %w", page, err)
	}
	if err != nil {
		return Draft{}, err
	}
	version, regex, err := versionOf(latest.Tag)
	if err != nil {
		return Draft{}, err
	}
	// A GitLab release may link anything, such as the files of one CI job.
	assets := slices.DeleteFunc(slices.Clone(latest.Assets), func(a upstream.Asset) bool { return templated(a.URL, version) == a.URL })
	if len(assets) == 0 && len(latest.Assets) > 0 {
		return Draft{}, utils.Refuse(ErrNoFile, "no file link of the release contains the version %s, so a recipe cannot follow new versions", version)
	}
	files, err := choose(assets, opts.Asset, true)
	if err != nil {
		return Draft{}, err
	}
	update := updateLine("git", page, regex, version)
	if p.Host == "github.com" {
		update = updateLine("github", p.Repo, regex, version)
	}
	return fromFiles(ctx, release{version: version, url: page, update: update, files: files}, opts)
}

func notFound(err error) bool {
	var status *upstream.StatusError
	return errors.As(err, &status) && status.Code == 404
}

// updateLine is the #AUTOUPDATE: line that adds the versions after version.
func updateLine(source, query, regex, version string) string {
	return "ph.version source=" + source + " query=" + query + " regex=" + regex + " min=" + version
}

// fromFiles makes a recipe that unpacks a file of the release for each architecture.
func fromFiles(ctx context.Context, rel release, opts Options) (Draft, error) {
	d := Draft{Version: rel.version}
	first, err := d.take(ctx, rel.files.first, opts)
	if err != nil {
		return Draft{}, err
	}
	taken := []accepted{first}
	other, err := d.takePartner(ctx, rel.files, first, opts)
	if err != nil {
		return Draft{}, err
	}
	if other != nil {
		taken = append(taken, *other)
	}
	d.Programs, d.Renamed = first.Programs, first.Renamed

	r := recipeOf(rel, opts)
	r.Step = first.Layout.Script(appOf(opts.Name))
	if first.Layout.Kind == archive.Unknown {
		r.Step = "# TODO: the layout of the archive is not recognized. Check where this step puts its files.\n" +
			archive.Layout{Kind: archive.Prefix, Strip: 1}.Script(appOf(opts.Name))
		d.warn("the layout of %s is not recognized. Finish the unpack step in the recipe", first.file.Name)
		if first.file.name.Arch == "" {
			d.warn("%s may be source code: its name has no CPU, and no program was found in it", first.file.Name)
		}
	}
	if strings.Contains(rel.version, ".") {
		r.Step = templated(r.Step, rel.version)
	}
	for _, t := range taken {
		link := templated(t.file.URL, rel.version)
		if left := archive.VersionOf(strings.ReplaceAll(filepath.Base(link), "{{version}}", "")); left != "" {
			d.warn("the link of %s has %s in it, which stays the same for every version", t.file.Name, left)
		}
		r.Inputs = append(r.Inputs, archive.Source{Arch: t.Arch, URL: link})
		d.Files = append(d.Files, File{Arch: t.Arch, Name: t.file.Name})
	}
	d.Text = r.Text()
	return d, nil
}

// recipeOf is the header lines every recipe of a release has.
func recipeOf(rel release, opts Options) archive.Recipe {
	return archive.Recipe{
		Desc:       opts.Name + " {{version}}",
		URL:        rel.url,
		Target:     opts.Name + "/{{version}}",
		Versions:   []string{rel.version},
		AutoUpdate: rel.update,
	}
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
