package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	artifactcache "github.com/condatainer/condatainer/internal/artifact/cache"
	"github.com/condatainer/condatainer/internal/artifact/compare"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/utils"
	"golang.org/x/sync/errgroup"
)

var (
	ErrNotFound  = errors.New("overlay identity not found")
	ErrAmbiguous = errors.New("overlay identity is ambiguous")
)

// Layout identifies the namespace containing a candidate.
type Layout string

const (
	LayoutFlat   Layout = "flat"
	LayoutStored Layout = "store"
)

// Candidate is a verified local artifact. Identity and Equiv were regenerated
// from its embedded sources and are not inferred from its filename.
type Candidate struct {
	Name     string      `json:"name"`
	Path     string      `json:"path"`
	Root     string      `json:"root"`
	Layout   Layout      `json:"layout"`
	Size     int64       `json:"size"`
	Identity meta.KeyRef `json:"identity"`
	Equiv    meta.KeyRef `json:"equiv"`
	// Created is when the build finished, zero when the overlay does not record it.
	Created time.Time `json:"created,omitzero"`
}

// Issue is an inventory entry that could not be trusted.
type Issue struct {
	Path  string `json:"path"`
	Error string `json:"error"`
}

// ScanOptions selects namespaces and an optional normalized artifact name.
// With neither namespace selected, both are scanned.
type ScanOptions struct {
	Dirs []string
	Name string
	// Match keeps the names it accepts, judged from the filename before the file
	// is read. Nil keeps every name.
	Match  func(name string) bool
	Flat   bool
	Stored bool
	// Uncached forces key regeneration for explicit validation commands.
	Uncached bool
}

// Report separates verified candidates from untrusted entries.
type Report struct {
	Candidates []Candidate `json:"candidates"`
	Issues     []Issue     `json:"issues,omitempty"`
}

type artifactReader func(string) (compare.Artifact, error)

// readArtifact reads the images of a scan. Injected for tests, which have no
// real image for key regeneration to read.
var readArtifact artifactReader = compare.Read

// Scan regenerates keys for every selected candidate. Directory errors and bad
// artifacts are returned as issues so one corrupt lower-priority entry cannot
// hide a valid one.
func Scan(opts ScanOptions) Report {
	if opts.Uncached {
		return scan(opts, readArtifact, nil)
	}
	batch := artifactcache.Default().NewBatch()
	report := scan(opts, readArtifact, batch)
	batch.Flush()
	return report
}

func scan(opts ScanOptions, read artifactReader, cache artifactcache.Access) Report {
	dirs := opts.Dirs
	if dirs == nil {
		dirs = config.GetImageSearchPaths()
	}
	if !opts.Flat && !opts.Stored {
		opts.Flat, opts.Stored = true, true
	}
	name := module.Normalize(opts.Name)
	wanted := func(found string) bool {
		return (name == "" || found == name) && (opts.Match == nil || opts.Match(found))
	}
	var entries []scanEntry
	for _, root := range dirs {
		if opts.Flat {
			entries = append(entries, listFlat(root, wanted)...)
		}
		if opts.Stored {
			entries = append(entries, listStored(root, wanted)...)
		}
	}
	return verifyAll(entries, read, cache)
}

// scanLimit bounds the images a scan reads at once.
const scanLimit = 8

// scanEntry is one file a scan found by its name, or with err a path it cannot use.
type scanEntry struct {
	path, root   string
	layout       Layout
	name, prefix string
	err          error
}

// verifyAll verifies entries at once and reports them in their order.
//   - Each read is a process and a few round trips to the image's file system, which overlap when run together.
func verifyAll(entries []scanEntry, read artifactReader, cache artifactcache.Access) Report {
	results := make([]Report, len(entries))
	var group errgroup.Group
	group.SetLimit(scanLimit)
	for i, entry := range entries {
		if entry.err != nil {
			results[i].addIssue(entry.path, entry.err)
			continue
		}
		group.Go(func() error {
			results[i].verify(entry.path, entry.root, entry.layout, entry.name, entry.prefix, read, cache)
			return nil
		})
	}
	_ = group.Wait()
	var report Report
	for _, result := range results {
		report.Candidates = append(report.Candidates, result.Candidates...)
		report.Issues = append(report.Issues, result.Issues...)
	}
	return report
}

// listFlat lists the plain-name builds in root that wanted accepts.
func listFlat(root string, wanted func(string) bool) []scanEntry {
	files, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return []scanEntry{{path: root, err: err}}
	}
	var entries []scanEntry
	for _, file := range files {
		if file.IsDir() || file.Type()&os.ModeSymlink != 0 || filepath.Ext(file.Name()) != ".sqf" {
			continue
		}
		name := image.DecodeArtifactName(strings.TrimSuffix(file.Name(), ".sqf"))
		if wanted(name) {
			entries = append(entries, scanEntry{path: filepath.Join(root, file.Name()), root: root, layout: LayoutFlat, name: name})
		}
	}
	return entries
}

// listStored lists the store entries of root that wanted accepts, and the .sqf files that cannot be one.
func listStored(root string, wanted func(string) bool) []scanEntry {
	dir := filepath.Join(root, DirName)
	files, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return []scanEntry{{path: dir, err: err}}
	}
	var entries []scanEntry
	for _, file := range files {
		if file.IsDir() {
			continue
		}
		path := filepath.Join(dir, file.Name())
		if file.Type()&os.ModeSymlink != 0 {
			if filepath.Ext(file.Name()) == ".sqf" {
				entries = append(entries, scanEntry{path: path, err: errors.New("store entries may not be symbolic links")})
			}
			continue
		}
		parsed, err := ParseFilename(file.Name())
		if err != nil {
			if filepath.Ext(file.Name()) == ".sqf" {
				entries = append(entries, scanEntry{path: path, err: err})
			}
			continue
		}
		if wanted(parsed.Name) {
			entries = append(entries, scanEntry{path: path, root: root, layout: LayoutStored, name: parsed.Name, prefix: parsed.Prefix})
		}
	}
	return entries
}

func (r *Report) verify(path, root string, layout Layout, addressedName, prefix string, read artifactReader, cache artifactcache.Access) {
	info, err := os.Lstat(path)
	if err != nil {
		r.addIssue(path, err)
		return
	}
	if !info.Mode().IsRegular() {
		r.addIssue(path, errors.New("not a regular file"))
		return
	}
	if cache != nil {
		if record, ok := cache.Lookup(path, info); ok && record.KeysVerified && record.Name != "" {
			identity := meta.KeyRef{Scheme: record.Identity.Scheme, SHA256: record.Identity.SHA256}
			equiv := meta.KeyRef{Scheme: record.Equiv.Scheme, SHA256: record.Equiv.SHA256}
			if cachedAddressValid(record.Name, identity, equiv, addressedName, prefix) {
				r.Candidates = append(r.Candidates, Candidate{
					Name: record.Name, Path: path, Root: root, Layout: layout,
					Size: info.Size(), Identity: identity, Equiv: equiv, Created: record.Created,
				})
				return
			}
		}
	}
	artifact, err := read(path)
	if err != nil {
		r.addIssue(path, errors.New(compare.Reason(err)))
		return
	}
	if reason := artifact.Unusable(); reason != "" {
		r.addIssue(path, errors.New(reason))
		return
	}
	identity := keyRef(artifact.IdentityScheme, artifact.Identity)
	equiv := keyRef(artifact.EquivScheme, artifact.Equiv)
	if _, err := ParseKeyRef(FormatKeyRef(identity)); err != nil {
		r.addIssue(path, fmt.Errorf("overlay carries no valid complete identity: %w", err))
		return
	}
	if _, err := ParseKeyRef(FormatKeyRef(equiv)); err != nil {
		r.addIssue(path, fmt.Errorf("overlay carries no valid complete equivalence key: %w", err))
		return
	}
	if artifact.Name != addressedName {
		r.addIssue(path, fmt.Errorf("filename names %q but overlay names %q", addressedName, artifact.Name))
		return
	}
	if prefix != "" && !strings.HasPrefix(identity.SHA256, prefix) {
		r.addIssue(path, fmt.Errorf("filename prefix %s does not match identity %s", prefix, identity.Digest()))
		return
	}
	r.Candidates = append(r.Candidates, Candidate{
		Name: artifact.Name, Path: path, Root: root, Layout: layout,
		Size: info.Size(), Identity: identity, Equiv: equiv, Created: artifact.Created,
	})
	if cache != nil {
		cache.Merge(path, info, func(record *artifactcache.Record) {
			record.Name = artifact.Name
			record.Identity = artifactcache.Key{Scheme: identity.Scheme, SHA256: identity.SHA256}
			record.Equiv = artifactcache.Key{Scheme: equiv.Scheme, SHA256: equiv.SHA256}
			record.Created = artifact.Created
			record.KeysVerified = true
		})
	}
}

func cachedAddressValid(name string, identity, equiv meta.KeyRef, addressedName, prefix string) bool {
	if name != addressedName {
		return false
	}
	if _, err := ParseKeyRef(FormatKeyRef(identity)); err != nil {
		return false
	}
	if _, err := ParseKeyRef(FormatKeyRef(equiv)); err != nil {
		return false
	}
	return prefix == "" || strings.HasPrefix(identity.SHA256, prefix)
}

// Select narrows the report to the entries q can name. An issue whose path does
// not parse as a store filename stays, since it cannot be ruled out.
func (r Report) Select(q IdentityQuery) Report {
	var out Report
	for _, candidate := range r.Candidates {
		if q.Matches(candidate.Identity) {
			out.Candidates = append(out.Candidates, candidate)
		}
	}
	for _, issue := range r.Issues {
		if parsed, err := ParseFilename(filepath.Base(issue.Path)); err != nil || q.matchesPrefix(parsed.Prefix) {
			out.Issues = append(out.Issues, issue)
		}
	}
	return out
}

// Unusable says why each image the scan found could not be taken, or "". A directory that could not be read is not an image.
//   - With more than one image, each reason is under its path.
func (r Report) Unusable() string {
	var images []Issue
	for _, issue := range r.Issues {
		if utils.IsSqf(issue.Path) {
			images = append(images, issue)
		}
	}
	if len(images) == 1 {
		return images[0].Error
	}
	out := make([]string, len(images))
	for i, issue := range images {
		out[i] = issue.Path + ":\n" + issue.Error
	}
	return strings.Join(out, "\n")
}

func (r *Report) addIssue(path string, err error) {
	r.Issues = append(r.Issues, Issue{Path: path, Error: err.Error()})
}

func keyRef(scheme, digest string) meta.KeyRef {
	return compare.Artifact{IdentityScheme: scheme, Identity: digest}.IdentityRef()
}

// ResolveIdentity returns the nearest verified candidate matching q. Multiple
// paths carrying the same complete identity are copies, not ambiguity.
func ResolveIdentity(name string, q IdentityQuery, dirs []string) (Candidate, Report, error) {
	report := Scan(ScanOptions{Dirs: dirs, Name: name})
	candidate, err := ResolveIdentityIn(name, q, report)
	return candidate, report, err
}

// ResolveIdentityIn is ResolveIdentity over a report already scanned.
func ResolveIdentityIn(name string, q IdentityQuery, report Report) (Candidate, error) {
	var matches []Candidate
	identities := make(map[meta.KeyRef]struct{})
	for _, candidate := range report.Candidates {
		if q.Matches(candidate.Identity) {
			matches = append(matches, candidate)
			identities[candidate.Identity] = struct{}{}
		}
	}
	if len(matches) == 0 {
		err := fmt.Errorf("%w: %s@%s", ErrNotFound, module.Normalize(name), queryString(q))
		if note := report.Unusable(); note != "" {
			err = fmt.Errorf("%w; installed and not usable:\n%s", err, note)
		}
		return Candidate{}, err
	}
	if len(identities) > 1 {
		return Candidate{}, fmt.Errorf("%w: %s@%s matches %d complete identities", ErrAmbiguous, module.Normalize(name), queryString(q), len(identities))
	}
	return matches[0], nil
}

// Equivalent returns verified candidates with the requested equivalence key.
func Equivalent(name string, q IdentityQuery, dirs []string) (Report, error) {
	return EquivalentIn(name, q, Scan(ScanOptions{Dirs: dirs, Name: name}))
}

// EquivalentIn is Equivalent over a report already scanned. It filters the report's candidates in place.
func EquivalentIn(name string, q IdentityQuery, report Report) (Report, error) {
	filtered := report.Candidates[:0]
	for _, candidate := range report.Candidates {
		if q.Matches(candidate.Equiv) {
			filtered = append(filtered, candidate)
		}
	}
	report.Candidates = filtered
	if len(filtered) == 0 {
		return report, fmt.Errorf("%w: no equivalent candidate for %s", ErrNotFound, module.Normalize(name))
	}
	return report, nil
}

// SortReport gives CLI and tests stable output independent of ReadDir details.
func SortReport(report *Report) {
	sort.SliceStable(report.Candidates, func(i, j int) bool { return report.Candidates[i].Path < report.Candidates[j].Path })
	sort.SliceStable(report.Issues, func(i, j int) bool { return report.Issues[i].Path < report.Issues[j].Path })
}

func queryString(q IdentityQuery) string {
	if q.Scheme != "" {
		return q.Scheme + "@sha256:" + q.SHA256
	}
	return q.SHA256
}
