package draft

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/condatainer/condatainer/internal/build/archive"
	"github.com/condatainer/condatainer/internal/catalog/source/upstream"
	"github.com/condatainer/condatainer/internal/utils"
)

// ErrNoCommand reports an npm package that installs no command.
var ErrNoCommand = errors.New("npm package has no command")

// exactVersion is a version of an npm package that is no range, such as ^1.2.
var exactVersion = regexp.MustCompile(`^\d+\.\d+\.\d+[0-9A-Za-z.+-]*$`)

// npm makes the recipe of an npm package: from its package for each architecture, or for one written in JavaScript an npm install.
func npm(ctx context.Context, c *upstream.Client, name string, opts Options) (Draft, error) {
	latest, err := c.LatestPackage(ctx, name)
	if notFound(err) {
		return Draft{}, fmt.Errorf("npm has no package %s: %w", name, err)
	}
	if err != nil {
		return Draft{}, err
	}
	version, regex, err := versionOf(latest.Version)
	if err != nil {
		return Draft{}, err
	}
	rel := release{version: version, url: codePage(latest.Repository, name), update: updateLine("npm", name, regex, version)}

	builds := builds(name, latest)
	if len(candidates(builds)) == 0 {
		return javaScript(rel, name, latest, opts)
	}
	if rel.files, err = choose(builds, opts.Asset, false); err != nil {
		return Draft{}, err
	}
	return fromFiles(ctx, rel, opts)
}

// builds are the files of the optional dependencies that hold the app built for one system.
//   - An app may depend on another project's builds too, such as a terminal library's. Its own have its scope, or its name or a command's in theirs.
//   - A dependency on npm:<package>@<version> is that package.
func builds(name string, p upstream.Package) []upstream.Asset {
	scope, _, scoped := strings.Cut(name, "/")
	own := append([]string{name[strings.LastIndex(name, "/")+1:]}, p.Commands...)
	var out []upstream.Asset
	for _, dep := range slices.Sorted(maps.Keys(p.Optional)) {
		if !(scoped && strings.HasPrefix(dep, scope+"/")) && !slices.ContainsFunc(own, func(s string) bool { return strings.Contains(dep, s) }) {
			continue
		}
		version := p.Optional[dep]
		if alias, ok := strings.CutPrefix(version, "npm:"); ok {
			at := strings.LastIndex(alias, "@")
			if at <= 0 {
				continue
			}
			dep, version = alias[:at], alias[at+1:]
		}
		if !exactVersion.MatchString(version) {
			continue
		}
		file := dep[strings.LastIndex(dep, "/")+1:] + "-" + version + ".tgz"
		out = append(out, upstream.Asset{Name: file, URL: "https://registry.npmjs.org/" + dep + "/-/" + file})
	}
	return out
}

// javaScript is the recipe of a package that runs on Node: Node from Conda, then npm install.
func javaScript(rel release, name string, p upstream.Package, opts Options) (Draft, error) {
	switch {
	case len(p.Commands) == 0:
		return Draft{}, utils.Refuse(ErrNoCommand, "%s installs no command, so it is a library and not an app", name)
	case len(opts.Asset) > 0:
		return Draft{}, utils.Refuse(ErrAsset, "%s is JavaScript and has no file for each CPU, so --asset cannot be used", name)
	case len(opts.Bin) > 0:
		return Draft{}, utils.Refuse(archive.ErrChoice, "%s is JavaScript and npm installs its commands, so --bin cannot be used", name)
	}
	r := recipeOf(rel, opts)
	r.Step = "# Node comes from Conda, and npm installs the app beside it.\n" +
		`micromamba create -y -q -p "$CNT_BUILD_PREFIX" -c conda-forge nodejs` + "\n" +
		`export PATH="$CNT_BUILD_PREFIX/bin:$PATH"` + "\n" +
		`export npm_config_cache="$CNT_BUILD_TMPDIR/npm"` + "\n" +
		`npm install -g --prefix "$CNT_BUILD_PREFIX" ` + name + "@{{version}}\n"
	return Draft{Text: r.Text(), Version: rel.version, Programs: p.Commands}, nil
}

// codePage is the web page of a package's code when npm has an https address of it that fits on a header line, else its page on npm.
func codePage(repository, name string) string {
	page := strings.TrimSuffix(strings.TrimPrefix(repository, "git+"), ".git")
	unsafe := func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune("{}@", r) }
	if strings.HasPrefix(page, "https://") && !strings.ContainsFunc(page, unsafe) {
		return page
	}
	return "https://www.npmjs.com/package/" + name
}
