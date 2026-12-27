package build

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/build/archive"
	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/utils"
)

// ErrProjectLink reports a link to a project where a link to one of its files is needed.
var ErrProjectLink = errors.New("the link is to a project, not a file")

// AppArchive is an archive or a program that was read, with the recipe that builds it.
type AppArchive struct {
	// Recipe is the path of the recipe, for FromExternalSource. It is gone after Close.
	Recipe string
	// Programs are the names the app has in bin.
	Programs []string
	// Renamed is the name in the archive of a program that takes the app's name, or empty.
	Renamed string

	file string
	dir  string
}

// CheckArchive refuses what the text of source alone shows: a link to a project, or a file for another system or CPU. It opens nothing.
func CheckArchive(source string) error {
	if isLink(source) {
		link, err := url.Parse(source)
		if err != nil || link.Host == "" {
			return errors.New("the --from link is not valid")
		}
		switch strings.TrimPrefix(link.Host, "www.") {
		case "github.com", "gitlab.com", "codeberg.org", "gitea.com":
			if strings.Count(strings.Trim(link.Path, "/"), "/") < 2 {
				return fmt.Errorf("%w; give the link of one release file", ErrProjectLink)
			}
		}
	}
	return archive.CheckName(archiveName(source), nativeArch())
}

// CheckArchiveFile refuses a file whose first bytes show that it is no archive or program that can be read. A link passes, since it is not downloaded.
func CheckArchiveFile(source string) error {
	if isLink(source) {
		return nil
	}
	if err := archive.CheckHead(source); err != nil {
		return fmt.Errorf("%s: %w", archiveName(source), err)
	}
	return nil
}

// OpenArchive reads source, a link or a file, and writes the recipe that builds it as the app nameVersion names.
//   - A link is downloaded, and Context has the build take that file. So it is fetched once, and what was inspected is what is built.
//   - bin names the programs to have in bin. With none, all of them are there.
//   - The caller closes it after the build.
func OpenArchive(ctx context.Context, source, nameVersion string, bin []string) (_ *AppArchive, err error) {
	if err := CheckArchive(source); err != nil {
		return nil, err
	}
	name := module.Normalize(nameVersion)
	app := appOf(name)
	if err := module.CheckPart(app); err != nil {
		return nil, err
	}

	scratch, err := config.EnsureTmpDir()
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(scratch, "cnt-from-")
	if err != nil {
		return nil, err
	}
	a := &AppArchive{Recipe: filepath.Join(dir, "recipe.sh"), file: source, dir: dir}
	defer func() {
		if err != nil {
			a.Close()
		}
	}()

	file, link := archiveName(source), ""
	if isLink(source) {
		link, a.file = source, filepath.Join(dir, "download", inputFileName(recipe.Input{Name: archive.Input, URL: source}))
		if err := os.Mkdir(filepath.Dir(a.file), 0o700); err != nil {
			return nil, err
		}
		logging.FromContext(ctx).Info(fmt.Sprintf("Downloading %s from %s", file, linkHost(source)), "kind", "note")
		if _, err := downloadHashed(ctx, source, a.file, file); err != nil {
			return nil, fmt.Errorf("cannot download %s from %s: %w", file, linkHost(source), err)
		}
	}

	found, err := archive.Inspect(ctx, a.file, file, app, bin...)
	if errors.Is(err, archive.ErrLayout) {
		return nil, fmt.Errorf("%w; write a build recipe for it and build that with --file", err)
	}
	if err != nil {
		return nil, err
	}
	if err := archive.CheckArch(file, found.Arch, nativeArch()); err != nil {
		return nil, err
	}
	a.Programs, a.Renamed = found.Programs, found.Renamed
	text := archive.Recipe{
		Desc:   strings.ReplaceAll(name, "/", " "),
		Inputs: []archive.Source{archive.SourceOf(nativeArch(), file, link)},
		Step:   found.Layout.Script(app),
	}.Text()
	if err := os.WriteFile(a.Recipe, []byte(text), utils.PermFile); err != nil {
		return nil, err
	}
	return a, nil
}

// Context returns a context whose build takes the file that was read.
func (a *AppArchive) Context(ctx context.Context) context.Context {
	return WithInputOverrides(ctx, []InputOverride{{Name: archive.Input, Value: a.file}})
}

// Close removes the recipe and the download. A local file that was read stays.
func (a *AppArchive) Close() { os.RemoveAll(a.dir) } //nolint:errcheck

func nativeArch() recipe.Arch { return recipe.Arch(meta.NativeArch()) }

// appOf is the app a name is for: the part before its version, or the whole of a name with one part.
func appOf(name string) string {
	parts := strings.Split(name, "/")
	return parts[max(0, len(parts)-2)]
}

// archiveName is the file name in a link or a path. A link's query is not part of it.
func archiveName(source string) string {
	if !isLink(source) {
		return filepath.Base(source)
	}
	link, err := url.Parse(source)
	if err != nil {
		return ""
	}
	if name := link.Path[strings.LastIndex(link.Path, "/")+1:]; name != "" {
		return name
	}
	return link.Host
}

// linkHost is the host of a link, with no user or password in it.
func linkHost(link string) string {
	u, err := url.Parse(link)
	if err != nil {
		return "the link"
	}
	return u.Host
}
