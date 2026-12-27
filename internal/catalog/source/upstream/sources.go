package upstream

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/catalog/source/autoupdate"
	"github.com/condatainer/condatainer/internal/registry"
)

// Versions is what an upstream gives for one #AUTOUPDATE: line, after its regex=.
type Versions struct {
	Values []string
	// Withdrawn holds the values that are still there and should not be added.
	Withdrawn map[string]bool
}

// Versions asks the source of u, which is not source=dep, for the versions it has.
func (c *Client) Versions(ctx context.Context, u autoupdate.Update) (Versions, error) {
	switch u.Source {
	case "listing":
		return c.listing(ctx, u)
	case "pypi":
		return c.pypi(ctx, u)
	}
	names, err := c.names(ctx, u)
	if err != nil {
		return Versions{}, err
	}
	values, err := apply(u.Regex, names)
	return Versions{Values: values}, err
}

// names asks a source that gives a list of names, which regex= is then matched against.
func (c *Client) names(ctx context.Context, u autoupdate.Update) ([]string, error) {
	switch u.Source {
	case "conda":
		channel, name, _ := strings.Cut(u.Query, "::")
		var out struct{ Versions []string }
		err := c.json(ctx, fmt.Sprintf("%s/package/%s/%s", c.Conda, url.PathEscape(channel), url.PathEscape(name)), &out)
		return out.Versions, err
	case "npm":
		var out struct{ Versions map[string]json.RawMessage }
		err := c.json(ctx, c.NPM+"/"+url.PathEscape(u.Query), &out)
		return slices.Sorted(maps.Keys(out.Versions)), err
	case "github":
		return c.releases(ctx, u.Query)
	case "docker":
		host, repository := autoupdate.DockerImage(u.Query)
		if host == "" {
			return c.dockerHub(ctx, repository, u.Filter)
		}
		return c.registryTags(ctx, host, repository)
	case "json":
		return c.jsonPath(ctx, u.Query, u.Path)
	case "xml":
		return c.xmlPath(ctx, u.Query, u.Path)
	case "git":
		return c.gitTags(ctx, u.Query)
	}
	return nil, fmt.Errorf("source=%s is not a source", u.Source)
}

// apply is the first group of pattern in each name that matches it, or every name when there is no pattern.
func apply(pattern string, names []string) ([]string, error) {
	if pattern == "" {
		return names, nil
	}
	rx, err := autoupdate.CompileRegex(pattern)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, name := range names {
		if m := rx.FindStringSubmatch(name); m != nil {
			out = append(out, m[min(1, len(m)-1)])
		}
	}
	return out, nil
}

func (c *Client) json(ctx context.Context, address string, out any) error {
	body, err := c.get(ctx, address)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("%s is not the JSON expected: %w", address, err)
	}
	return nil
}

// text is the body at address, decompressed when it is a gzip file.
func (c *Client) text(ctx context.Context, address string) ([]byte, error) {
	body, err := c.get(ctx, address)
	if err != nil || !bytes.HasPrefix(body, []byte{0x1f, 0x8b}) {
		return body, err
	}
	r, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", address, err)
	}
	out, err := io.ReadAll(io.LimitReader(r, maxBody+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", address, err)
	}
	if len(out) > maxBody {
		return nil, fmt.Errorf("%s holds more than %d MiB", address, maxBody>>20)
	}
	return out, nil
}

// listing is every match of regex= in the page.
func (c *Client) listing(ctx context.Context, u autoupdate.Update) (Versions, error) {
	rx, err := autoupdate.CompileRegex(u.Regex)
	if err != nil {
		return Versions{}, err
	}
	body, err := c.text(ctx, u.Query)
	if err != nil {
		return Versions{}, err
	}
	var out Versions
	for _, m := range rx.FindAllSubmatch(body, -1) {
		out.Values = append(out.Values, string(m[min(1, len(m)-1)]))
	}
	return out, nil
}

// pypi is every release of a project. One with no file left that is not yanked is withdrawn.
func (c *Client) pypi(ctx context.Context, u autoupdate.Update) (Versions, error) {
	var out struct {
		Releases map[string][]struct{ Yanked bool }
	}
	if err := c.json(ctx, c.PyPI+"/pypi/"+url.PathEscape(u.Query)+"/json", &out); err != nil {
		return Versions{}, err
	}
	var res Versions
	usable := map[string]bool{} // a value two releases give is usable when either is
	for _, release := range slices.Sorted(maps.Keys(out.Releases)) {
		values, err := apply(u.Regex, []string{release})
		if err != nil {
			return Versions{}, err
		}
		kept := slices.ContainsFunc(out.Releases[release], func(f struct{ Yanked bool }) bool { return !f.Yanked })
		for _, v := range values {
			res.Values = append(res.Values, v)
			usable[v] = usable[v] || kept
		}
	}
	res.Withdrawn = map[string]bool{}
	for v, ok := range usable {
		if !ok {
			res.Withdrawn[v] = true
		}
	}
	return res, nil
}

// releases is the tag of every full release of a GitHub repository.
func (c *Client) releases(ctx context.Context, repo string) ([]string, error) {
	var tags []string
	for page := 1; page <= maxPages; page++ {
		var out []struct {
			Tag        string `json:"tag_name"`
			Draft      bool
			Prerelease bool
		}
		if err := c.json(ctx, fmt.Sprintf("%s/repos/%s/releases?per_page=100&page=%d", c.GitHub, repo, page), &out); err != nil {
			return nil, err
		}
		for _, r := range out {
			if !r.Draft && !r.Prerelease {
				tags = append(tags, r.Tag)
			}
		}
		if len(out) < 100 {
			return tags, nil
		}
	}
	return nil, endless(repo)
}

// Release is one release of a project, with the files it offers.
type Release struct {
	Tag    string
	Assets []Asset
}

// Asset is one file of a release.
type Asset struct {
	Name string
	URL  string
	Size int64
}

// LatestRelease is the newest release of repo on host, which is github.com, gitlab.com, codeberg.org or gitea.com. All but GitLab leave out a pre-release.
func (c *Client) LatestRelease(ctx context.Context, host, repo string) (Release, error) {
	switch host {
	case "github.com":
		return c.latest(ctx, c.GitHub+"/repos/"+repo+"/releases/latest")
	case "codeberg.org":
		return c.latest(ctx, c.Codeberg+"/api/v1/repos/"+repo+"/releases/latest")
	case "gitea.com":
		return c.latest(ctx, c.Gitea+"/api/v1/repos/"+repo+"/releases/latest")
	case "gitlab.com":
		return c.latestGitLab(ctx, repo)
	}
	return Release{}, fmt.Errorf("the releases on %s are not read", host)
}

// latest reads a release as GitHub, Gitea and Forgejo, which Codeberg runs, all describe it.
func (c *Client) latest(ctx context.Context, address string) (Release, error) {
	var out struct {
		Tag    string `json:"tag_name"`
		Assets []struct {
			Name string
			URL  string `json:"browser_download_url"`
			Size int64
		}
	}
	if err := c.json(ctx, address, &out); err != nil {
		return Release{}, err
	}
	r := Release{Tag: out.Tag}
	for _, a := range out.Assets {
		r.Assets = append(r.Assets, Asset(a))
	}
	return r, nil
}

// latestGitLab is the newest release of a GitLab project, with no sizes.
//   - The files are the links the project added. A link's name may be a description, so the file name is the end of its address.
//   - The direct address has the tag in it as written, where the address behind it may have the version escaped.
//   - For a file on another server the direct address answers with a page that asks before it goes on, so the address behind it is taken.
func (c *Client) latestGitLab(ctx context.Context, project string) (Release, error) {
	var out struct {
		Tag    string `json:"tag_name"`
		Assets struct {
			Links []struct {
				URL    string
				Direct string `json:"direct_asset_url"`
			}
		}
	}
	if err := c.json(ctx, c.GitLab+"/api/v4/projects/"+url.PathEscape(project)+"/releases/permalink/latest", &out); err != nil {
		return Release{}, err
	}
	r := Release{Tag: out.Tag}
	for _, l := range out.Assets.Links {
		address := l.Direct
		if !strings.HasPrefix(l.URL, "https://gitlab.com/") {
			address = l.URL
		}
		if link, err := url.Parse(address); err == nil {
			r.Assets = append(r.Assets, Asset{Name: path.Base(link.Path), URL: address})
		}
	}
	return r, nil
}

// Package is the newest version of an npm package.
type Package struct {
	Version string
	// Commands are the names it installs in bin, sorted.
	Commands []string
	// Repository is the address of its code as npm has it, such as git+https://github.com/o/r.git.
	Repository string
	// Optional is its optional dependencies: the version of each, by name.
	Optional map[string]string
}

// LatestPackage is the version of an npm package that its latest tag names.
func (c *Client) LatestPackage(ctx context.Context, name string) (Package, error) {
	var out struct {
		Version              string
		Bin                  json.RawMessage
		Repository           json.RawMessage
		OptionalDependencies map[string]string
	}
	if err := c.json(ctx, c.NPM+"/"+url.PathEscape(name)+"/latest", &out); err != nil {
		return Package{}, err
	}
	p := Package{Version: out.Version, Optional: out.OptionalDependencies}
	// Each is one text, or an object. A single command has the package's own name.
	var commands map[string]string
	var one string
	if json.Unmarshal(out.Bin, &commands) == nil {
		p.Commands = slices.Sorted(maps.Keys(commands))
	} else if json.Unmarshal(out.Bin, &one) == nil && one != "" {
		p.Commands = []string{name[strings.LastIndex(name, "/")+1:]}
	}
	var repository struct{ URL string }
	if json.Unmarshal(out.Repository, &repository) == nil {
		p.Repository = repository.URL
	} else {
		_ = json.Unmarshal(out.Repository, &p.Repository)
	}
	return p, nil
}

func endless(what string) error {
	return fmt.Errorf("%s did not end in %d pages, and a cut list reads as removed versions", what, maxPages)
}

// dockerHub is the tags of a Docker Hub repository. Each filter is a part of a name that Docker Hub searches for.
func (c *Client) dockerHub(ctx context.Context, repository string, filters []string) ([]string, error) {
	first := c.DockerHub + "/v2/repositories/" + repository + "/tags?page_size=100"
	starts := []string{first}
	if len(filters) > 0 {
		starts = nil
		for _, f := range filters {
			starts = append(starts, first+"&name="+url.QueryEscape(f))
		}
	}
	var tags []string
	seen := map[string]bool{}
	for _, next := range starts {
		for page := 0; next != ""; page++ {
			switch {
			case page >= maxPages:
				return nil, endless(repository)
			case seen[next]:
				return nil, fmt.Errorf("%s pages in a circle at %s", repository, next)
			case !strings.HasPrefix(next, c.DockerHub+"/"):
				return nil, fmt.Errorf("%s names a next page on another server: %s", repository, next)
			}
			seen[next] = true
			var out struct {
				Next    string
				Results []struct{ Name string }
			}
			if err := c.json(ctx, next, &out); err != nil {
				return nil, err
			}
			for _, r := range out.Results {
				tags = append(tags, r.Name)
			}
			next = out.Next
		}
	}
	return tags, nil
}

// registryTags is the tag list of a repository on an OCI registry, given up when c.Timeout passes without a page.
func (c *Client) registryTags(ctx context.Context, host, repository string) ([]string, error) {
	name := host + "/" + repository
	a, ok := c.cache["tags "+name]
	if !ok {
		a = &answer{}
		a.err = c.retry(ctx, func() error {
			bounded, cancel := context.WithCancelCause(ctx)
			defer cancel(nil)
			silent := fmt.Errorf("%s sent no page of tags in %s", name, c.Timeout)
			idle := time.AfterFunc(c.Timeout, func() { cancel(silent) })
			defer idle.Stop()
			tags, err := registry.ListTagPages(bounded, host, repository, maxPages, func() { idle.Reset(c.Timeout) })
			switch {
			case err != nil && errors.Is(context.Cause(bounded), silent):
				return transient{silent}
			case errors.Is(err, registry.ErrUnavailable) || errors.Is(err, registry.ErrRateLimited):
				return transient{err}
			}
			a.body = []byte(strings.Join(tags, "\n"))
			return err
		})
		c.cache["tags "+name] = a
	}
	if a.err != nil {
		return nil, a.err
	}
	return strings.Fields(string(a.body)), nil
}

// jsonPath is the strings and numbers at path: keys joined by dots, where a key ending in [] walks the list under it.
func (c *Client) jsonPath(ctx context.Context, address, path string) ([]string, error) {
	body, err := c.get(ctx, address)
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var root any
	if err := decoder.Decode(&root); err != nil {
		return nil, fmt.Errorf("%s is not JSON: %w", address, err)
	}
	values := []any{root}
	for _, part := range strings.Split(path, ".") {
		key, walk := strings.CutSuffix(part, "[]")
		var next []any
		for _, v := range values {
			if key != "" {
				object, _ := v.(map[string]any)
				under, ok := object[key]
				if !ok {
					continue
				}
				v = under
			}
			if walk {
				list, _ := v.([]any)
				next = append(next, list...)
			} else {
				next = append(next, v)
			}
		}
		values = next
	}
	var out []string
	for _, v := range values {
		switch v := v.(type) {
		case string:
			out = append(out, v)
		case json.Number:
			out = append(out, v.String())
		}
	}
	return out, nil
}

// xmlPath is the text of each element at path: the names below the root element, joined by '/'.
func (c *Client) xmlPath(ctx context.Context, address, path string) ([]string, error) {
	body, err := c.text(ctx, address)
	if err != nil {
		return nil, err
	}
	want := strings.Split(strings.Trim(path, "/"), "/")
	decoder := xml.NewDecoder(bytes.NewReader(body))
	var stack, out []string
	var text strings.Builder
	reading := false // in an element at path, before any element inside it
	take := func() {
		if reading {
			out = append(out, strings.TrimSpace(text.String()))
			reading = false
		}
	}
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%s is not XML: %w", address, err)
		}
		switch t := token.(type) {
		case xml.StartElement:
			take()
			stack = append(stack, t.Name.Local)
			if reading = slices.Equal(stack[1:], want); reading {
				text.Reset()
			}
		case xml.CharData:
			if reading {
				text.Write(t)
			}
		case xml.EndElement:
			take()
			stack = stack[:len(stack)-1]
		}
	}
}

// gitWaitDelay is how long the program git starts to talk to the server may hold git's output open once git has ended.
const gitWaitDelay = 2 * time.Second

// gitTags is the tags git lists for a repository, given up when git takes longer than c.Timeout.
func (c *Client) gitTags(ctx context.Context, address string) ([]string, error) {
	a, ok := c.cache["git "+address]
	if !ok {
		a = &answer{}
		a.err = c.retry(ctx, func() error {
			bounded, cancel := context.WithTimeout(ctx, c.Timeout)
			defer cancel()
			cmd := exec.CommandContext(bounded, "git", "ls-remote", "--tags", "--refs", "--", address)
			cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
			cmd.WaitDelay = gitWaitDelay
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err == nil {
				a.body = out
				return nil
			}
			if errors.Is(err, exec.ErrNotFound) {
				return err
			}
			if bounded.Err() != nil && ctx.Err() == nil {
				return transient{fmt.Errorf("%s did not answer in %s", address, c.Timeout)}
			}
			said := strings.Join(strings.Fields(stderr.String()), " ")
			return transient{fmt.Errorf("git ls-remote %s failed: %s", address, said)}
		})
		c.cache["git "+address] = a
	}
	if a.err != nil {
		return nil, a.err
	}
	var tags []string
	for _, line := range strings.Split(string(a.body), "\n") {
		if _, tag, ok := strings.Cut(line, "refs/tags/"); ok {
			tags = append(tags, tag)
		}
	}
	return tags, nil
}
