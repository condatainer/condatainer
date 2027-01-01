package conda

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Installed is what an environment holds, read from its own files.
type Installed struct {
	Packages []Package
	Pip      []PipPackage
}

// PipPackage is one package that pip installed.
type PipPackage struct {
	Name    string
	Version string
	// Link is where the exact package comes from, with its commit or SHA-256. Empty when only the version is known.
	Link string
	// Local reports a package installed from a path of the machine, which no other machine has.
	Local bool
}

// Requirement is p as pip reads it: name @ link, or name==version without a link.
func (p PipPackage) Requirement() string {
	if p.Link == "" {
		return p.Name + "==" + p.Version
	}
	return p.Name + " @ " + p.Link
}

// pypiFiles starts the link of every file on PyPI, where a version never changes.
const pypiFiles = "https://files.pythonhosted.org/"

// dependency is p as environment.yml lists it: a file of PyPI by its version, and any other link whole.
//   - It depends on the recorded line alone, so an overlay rebuilt from its list writes the same file.
func (p PipPackage) dependency() string {
	if strings.HasPrefix(p.Link, pypiFiles) {
		return p.Name + "==" + p.Version
	}
	return p.Requirement()
}

// LocalPip returns the names of the pip packages that came from a path of the machine.
func (in Installed) LocalPip() []string {
	var names []string
	for _, p := range in.Pip {
		if p.Local {
			names = append(names, p.Name)
		}
	}
	return names
}

// condaRecord is the part of a conda-meta file that is read.
type condaRecord struct {
	Package
	Files        []string `json:"files"`
	SitePackages string   `json:"python_site_packages_path"`
}

// ReadInstalled reads the packages of the environment in env.
//   - The Conda packages come from conda-meta.
//   - A package of the environment's Python that no conda-meta file lists is from pip.
//   - report is what pip wrote for PIP_REPORT, or nil. It gives the exact file of a package, which the package's own record leaves out.
func ReadInstalled(env fs.FS, report []byte) (Installed, error) {
	var in Installed
	records, err := fs.Glob(env, "conda-meta/*.json")
	if err != nil {
		return in, err
	}
	sitePackages := ""
	owned := map[string]bool{}
	for _, name := range records {
		data, err := fs.ReadFile(env, name)
		if err != nil {
			return in, err
		}
		var rec condaRecord
		if err := json.Unmarshal(data, &rec); err != nil {
			return in, fmt.Errorf("conda: cannot read %s: %w", name, err)
		}
		if rec.Name == "" || rec.Version == "" {
			return in, fmt.Errorf("conda: %s has no name or version", name)
		}
		in.Packages = append(in.Packages, rec.Package)
		for _, file := range rec.Files {
			owned[file] = true
			owned[path.Dir(file)] = true
		}
		if rec.Name == "python" {
			sitePackages = rec.SitePackages
			if sitePackages == "" {
				parts := append(strings.Split(rec.Version, "."), "")
				sitePackages = "lib/python" + parts[0] + "." + parts[1] + "/site-packages"
			}
		}
	}

	if sitePackages != "" {
		if in.Pip, err = readPip(env, sitePackages, owned); err != nil {
			return in, err
		}
	}
	reported, err := parsePipReport(report)
	if err != nil {
		return in, err
	}
	for _, p := range reported {
		i := slices.IndexFunc(in.Pip, func(have PipPackage) bool { return have.Name == p.Name })
		switch {
		case i < 0:
			in.Pip = append(in.Pip, p)
		case in.Pip[i].Version == p.Version:
			in.Pip[i] = p
		}
	}
	return in, nil
}

// readPip reads the package records in dir that owned, the files of Conda packages, does not hold.
func readPip(env fs.FS, dir string, owned map[string]bool) ([]PipPackage, error) {
	entries, err := fs.ReadDir(env, dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []PipPackage
	for _, entry := range entries {
		record := path.Join(dir, entry.Name())
		if !isPipRecord(entry.Name()) || owned[record] {
			continue
		}
		p, err := readPipRecord(env, record, entry.IsDir())
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// isPipRecord reports whether name is the record of an installed Python package. pip keeps one it is removing under a name that starts with "~".
func isPipRecord(name string) bool {
	return !strings.HasPrefix(name, "~") &&
		(strings.HasSuffix(name, ".dist-info") || strings.HasSuffix(name, ".egg-info"))
}

// readPipRecord reads one package record. An old one can be a file by itself.
func readPipRecord(env fs.FS, record string, isDir bool) (PipPackage, error) {
	metadata := record
	if isDir {
		metadata = path.Join(record, "METADATA")
		if strings.HasSuffix(record, ".egg-info") {
			metadata = path.Join(record, "PKG-INFO")
		}
	}
	data, err := fs.ReadFile(env, metadata)
	if err != nil {
		return PipPackage{}, err
	}
	p := PipPackage{}
	for line := range strings.Lines(string(data)) {
		key, value, ok := strings.Cut(strings.TrimRight(line, "\r\n"), ":")
		if !ok {
			break // the headers end at the first empty line
		}
		switch strings.ToLower(key) {
		case "name":
			p.Name = pipName(value)
		case "version":
			p.Version = strings.TrimSpace(value)
		}
	}
	if !isDir {
		return p, p.check()
	}
	data, err = fs.ReadFile(env, path.Join(record, "direct_url.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return p, p.check()
	}
	if err != nil {
		return p, err
	}
	var origin pipOrigin
	if err := json.Unmarshal(data, &origin); err != nil {
		return p, fmt.Errorf("conda: cannot read the address of %s: %w", p.Name, err)
	}
	p.Link, p.Local = origin.link()
	return p, p.check()
}

// pipOrigin is where pip got a package from, as its report and direct_url.json write it.
type pipOrigin struct {
	URL          string `json:"url"`
	Subdirectory string `json:"subdirectory"`
	VCS          *struct {
		Name   string `json:"vcs"`
		Commit string `json:"commit_id"`
	} `json:"vcs_info"`
	Archive *struct {
		Hash   string            `json:"hash"`
		Hashes map[string]string `json:"hashes"`
	} `json:"archive_info"`
	Dir *struct{} `json:"dir_info"`
}

// link is the origin as a requirement names it, without a login. local reports a path of the machine, which has no link.
func (o pipOrigin) link() (link string, local bool) {
	if o.Dir != nil || strings.HasPrefix(strings.ToLower(o.URL), "file:") {
		return "", true
	}
	link = withoutLogin(o.URL)
	var fragment []string
	switch {
	case o.VCS != nil:
		link = o.VCS.Name + "+" + link + "@" + o.VCS.Commit
	case o.Archive != nil:
		sum := o.Archive.Hashes["sha256"]
		if sum == "" {
			sum, _ = strings.CutPrefix(o.Archive.Hash, "sha256=")
		}
		if isSHA256(sum) {
			fragment = append(fragment, "sha256="+sum)
		}
	}
	if o.Subdirectory != "" {
		fragment = append(fragment, "subdirectory="+o.Subdirectory)
	}
	if len(fragment) > 0 {
		link += "#" + strings.Join(fragment, "&")
	}
	return link, false
}

// parsePipReport reads the packages of a pip installation report. Empty data has none.
func parsePipReport(data []byte) ([]PipPackage, error) {
	if len(data) == 0 {
		return nil, nil
	}
	var report struct {
		Install []struct {
			Origin   pipOrigin `json:"download_info"`
			Metadata struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"metadata"`
		} `json:"install"`
	}
	if err := json.Unmarshal(data, &report); err != nil {
		return nil, fmt.Errorf("conda: cannot read the report of pip: %w", err)
	}
	var out []PipPackage
	for _, entry := range report.Install {
		p := PipPackage{Name: pipName(entry.Metadata.Name), Version: entry.Metadata.Version}
		p.Link, p.Local = entry.Origin.link()
		if err := p.check(); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// check refuses a package that one line cannot name.
func (p PipPackage) check() error {
	if p.Version == "" || !pipLine.MatchString(pipMark+p.Requirement()) {
		return fmt.Errorf("conda: a pip package has no usable name, version or address: %q", p.Requirement())
	}
	return nil
}

var pipNameSeparators = regexp.MustCompile(`[-_.]+`)

// pipName is name in the one spelling that pip compares names in.
func pipName(name string) string {
	return strings.ToLower(pipNameSeparators.ReplaceAllString(strings.TrimSpace(name), "-"))
}

var condaToken = regexp.MustCompile(`/t/[^/]+/`)

// withoutLogin is link without what can hold a login: the user, the query, and the token of a Conda channel.
//   - The user git of an SSH address stays, since every address of a Git host has it.
func withoutLogin(link string) string {
	scheme, rest, ok := strings.Cut(link, "://")
	if !ok {
		return link
	}
	rest, _, _ = strings.Cut(rest, "?")
	host, file, hasFile := strings.Cut(rest, "/")
	if i := strings.LastIndexByte(host, '@'); i >= 0 {
		user, _, _ := strings.Cut(host[:i], ":")
		if host = host[i+1:]; user == "git" && scheme == "ssh" {
			host = "git@" + host
		}
	}
	if !hasFile {
		return scheme + "://" + host
	}
	return scheme + "://" + host + condaToken.ReplaceAllString("/"+file, "/")
}

// WithoutLogins returns channels as an image may record them, each without a login or token.
func WithoutLogins(channels []string) []string {
	out := make([]string, len(channels))
	for i, channel := range channels {
		out[i] = strings.TrimSuffix(withoutLogin(channel+"/"), "/")
	}
	return out
}

func isSHA256(s string) bool {
	return len(s) == 64 && strings.Trim(s, "0123456789abcdef") == ""
}
