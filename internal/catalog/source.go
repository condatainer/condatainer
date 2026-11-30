package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	recipesDir     = "recipes"
	helpersDir     = "helpers"
	recipeIndex    = "index/recipes.json.gz"
	descriptorFile = "source.json"
)

// ErrNotProvided reports that no source offers a name. It is an outcome rather
// than a failure: the caller has a fallback this package must not know about.
var ErrNotProvided = errors.New("catalog: no source provides this")

// ErrUnreadable reports a source that refused a read, or has nothing at the
// path: a wrong URL or directory, or a private repository read without a token.
var ErrUnreadable = errors.New("catalog: source refused the read or has nothing there")

// ErrTokenRefused reports that a source refused its stored token, and refused
// the read without it too.
var ErrTokenRefused = errors.New("catalog: the stored token was refused")

// Spec is one configured source: a local handle, a base, and the token stored
// for it, if any. This is how config gets in without being imported.
type Spec struct {
	Name, Base string
	Token      *Token
}

// Token is a recipe-source token and where it is stored. The secret is
// unexported so printing a Token or a Spec never shows it.
type Token struct {
	Key    string // the credential key it is stored under
	Layer  string // the config layer that holds it
	secret string
}

// NewToken wraps a secret with the key and layer it was found under.
func NewToken(secret, key, layer string) *Token {
	return &Token{Key: key, Layer: layer, secret: secret}
}

// String names the token by where it is stored, never by its value.
func (t *Token) String() string { return fmt.Sprintf("%s (%s layer)", t.Key, t.Layer) }

// Descriptor is a source's source.json.
type Descriptor struct {
	SchemaVersion int `json:"schema_version"`
	// Source is the collection's own code repository, recorded into every
	// artifact it builds as manifest build.source and published as
	// org.opencontainers.image.source.
	//
	// Named for what it becomes rather than what it looks like: `repository`
	// means an OCI repository coordinate everywhere else in the tree
	// (lock.Remote, oras' Reference), and one word cannot carry both.
	Source        string `json:"source"`
	DefaultDistro string `json:"default_distro"`
	OCI           OCI    `json:"oci,omitzero"`
}

// OCI is the registry a source's artifacts are published to and pulled from.
type OCI struct {
	Registry string `json:"registry,omitempty"`
	Audience string `json:"audience,omitempty"`
}

// Source is one collection of recipes and helpers.
type Source struct {
	Name string // the local handle from config
	Base string // HTTP base URL or filesystem path
	Desc Descriptor
	// DescriptorErr reports that source.json existed but was not usable. Recipes
	// remain available: a broken optional descriptor must not erase a collection,
	// but callers must not trust its registry or provenance defaults.
	DescriptorErr error

	// Stale is set when an index was served from cache after a fetch failed.
	// What that means — a note, or a stop — is the caller's.
	Stale bool
	// Err is set when the source could not be reached and had nothing cached.
	// It does not remove the source from the catalog, so list can say so.
	Err error
	// Skipped are the recipes the source could not read. Each keeps its names
	// claimed, so no later source and no conda fallback answers for them.
	Skipped []SkippedRecipe

	// Token is what reads send, or nil for a source read without one.
	Token *Token
	// TokenRefused is set when the source refused Token and answered without it.
	// Later reads skip the token; reporting it is the caller's.
	TokenRefused bool

	b backend

	mu     sync.Mutex
	loaded bool
	cached map[string]*Entry
	views  map[string]map[string]*Entry // cached as each architecture sees it
}

// Entries reads what this source offers, once, as the architecture of ctx sees it.
//   - A walk or an index fetch is repeated for every lookup otherwise, and a collection does not change under a running command.
//   - A template with #PH: lists per architecture offers the lists of ArchOf(ctx). The others are shared by every architecture.
func (s *Source) Entries(ctx context.Context) (map[string]*Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.loaded {
		s.loaded = true
		s.cached, s.Skipped, s.Err = s.b.entries(ctx)
	}
	if s.Err != nil {
		return s.cached, s.Err
	}
	arch := ArchOf(ctx)
	if view, ok := s.views[arch]; ok {
		return view, nil
	}
	view := make(map[string]*Entry, len(s.cached))
	for name, e := range s.cached {
		view[name] = e.ForArch(arch)
	}
	if s.views == nil {
		s.views = map[string]map[string]*Entry{}
	}
	s.views[arch] = view
	return view, nil
}

// Catalog is the configured sources in order. Earlier entries shadow later
// ones, matching image search, the config chain, and PATH.
type Catalog []*Source

// backend is how a source is read. Open picks one from the shape of Base and
// nothing switches on it afterwards.
type backend interface {
	entries(ctx context.Context) (map[string]*Entry, []SkippedRecipe, error)
	read(ctx context.Context, path string) ([]byte, error)
	readFresh(ctx context.Context, path string) ([]byte, error)
}

// Open prepares the configured sources. A source that cannot be reached keeps
// its place with Err set, since dropping it would silently promote the next
// source's recipes under first-wins ordering.
func Open(ctx context.Context, specs []Spec, cache Cache) (Catalog, error) {
	if len(specs) == 0 {
		return nil, errors.New("catalog: no sources configured")
	}
	cat := make(Catalog, 0, len(specs))
	for _, spec := range specs {
		if spec.Base == "" {
			return nil, fmt.Errorf("catalog: source %q has no base", spec.Name)
		}
		s := &Source{Name: spec.Name, Base: spec.Base}
		if isURL(spec.Base) {
			s.Token = spec.Token
			s.b = &httpBackend{src: s, cache: cache}
		} else {
			s.b = &dirBackend{src: s}
		}
		s.loadDescriptor(ctx)
		cat = append(cat, s)
	}
	return cat, nil
}

// Probe checks that spec can be read as given, without a cache: a directory
// needs its recipes/ directory, an HTTP source its index. The Source returned
// carries its descriptor and TokenRefused.
func Probe(ctx context.Context, spec Spec) (*Source, error) {
	s := &Source{Name: spec.Name, Base: spec.Base}
	if !isURL(spec.Base) {
		if info, err := os.Stat(filepath.Join(spec.Base, recipesDir)); err != nil || !info.IsDir() {
			return nil, fmt.Errorf("%w: %s has no %s directory", ErrUnreadable, spec.Base, recipesDir)
		}
		s.b = &dirBackend{src: s}
		s.loadDescriptor(ctx)
		return s, nil
	}
	s.Token = spec.Token
	h := &httpBackend{src: s}
	s.b = h
	if _, _, err := h.entries(ctx); err != nil {
		return nil, err
	}
	s.loadDescriptor(ctx)
	return s, nil
}

// loadDescriptor reads source.json. A source without one still works — a plain
// directory of recipes is the simplest collection there is — so only the
// provenance and default base are lost.
func (s *Source) loadDescriptor(ctx context.Context) {
	data, err := s.b.read(ctx, descriptorFile)
	if err != nil {
		return
	}
	desc, err := parseDescriptor(data)
	if err != nil {
		s.DescriptorErr = err
		return
	}
	s.Desc = desc
}

// DescriptorSchemaVersion is the source.json format this build reads.
const DescriptorSchemaVersion = 1

// parseDescriptor decodes and validates source.json.
//   - The schema version is required, and a version this build does not read is rejected.
//   - An unknown field is ignored, so a source can add a key without raising the version.
//   - The OCI registry is normalized to a registry/repository root.
func parseDescriptor(data []byte) (Descriptor, error) {
	var head struct {
		SchemaVersion int `json:"schema_version"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return Descriptor{}, fmt.Errorf("catalog: decode source descriptor: %w", err)
	}
	if head.SchemaVersion != DescriptorSchemaVersion {
		hint := ""
		if head.SchemaVersion > DescriptorSchemaVersion {
			hint = "; update CondaTainer"
		}
		return Descriptor{}, fmt.Errorf("catalog: source descriptor is schema_version %d (this build reads %d)%s",
			head.SchemaVersion, DescriptorSchemaVersion, hint)
	}
	var desc Descriptor
	if err := json.Unmarshal(data, &desc); err != nil {
		return Descriptor{}, fmt.Errorf("catalog: decode source descriptor: %w", err)
	}
	if err := ValidSourceURL(desc.Source); err != nil {
		return Descriptor{}, fmt.Errorf("catalog: source descriptor: %w", err)
	}
	if err := desc.OCI.normalize(); err != nil {
		return Descriptor{}, err
	}
	return desc, nil
}

// ValidSourceURL reports whether raw is usable as org.opencontainers.image.source.
//   - Empty is valid and omits the annotation.
//   - It checks shape only: whether the repository exists cannot be answered offline.
//   - The scheme matters, because a registry links a package to a repository by exact URL match and anything else links nothing.
func ValidSourceURL(raw string) error {
	source := strings.TrimSpace(raw)
	if source == "" {
		return nil
	}
	if strings.ContainsAny(source, " \t\r\n") {
		return fmt.Errorf("source %q contains whitespace", source)
	}
	if !strings.HasPrefix(source, "https://") && !strings.HasPrefix(source, "http://") {
		return fmt.Errorf("source %q is not an http(s) URL", source)
	}
	return nil
}

func (o *OCI) normalize() error {
	o.Audience = strings.ToLower(strings.TrimSpace(o.Audience))
	if o.Audience == "" {
		o.Audience = "public"
	}
	if o.Audience != "public" && o.Audience != "restricted" {
		return fmt.Errorf("catalog: OCI audience must be public or restricted, got %q", o.Audience)
	}
	if strings.TrimSpace(o.Registry) == "" {
		o.Registry = ""
		return nil
	}
	var err error
	if o.Registry, err = NormalizeRepository(o.Registry); err != nil {
		return fmt.Errorf("catalog: OCI registry: %w", err)
	}
	return nil
}

// NormalizeRepository tidies an OCI repository coordinate such as ghcr.io/lab/cnt.
//   - A scheme and trailing slashes are dropped.
//   - It needs a host and a path. Docker Hub takes exactly user/repo.
func NormalizeRepository(coordinate string) (string, error) {
	coordinate = strings.TrimSpace(coordinate)
	coordinate = strings.TrimPrefix(coordinate, "oci://")
	coordinate = strings.TrimRight(coordinate, "/")
	host, path, found := strings.Cut(coordinate, "/")
	if coordinate == "" || strings.Contains(coordinate, "://") ||
		strings.ContainsAny(coordinate, " \t\r\n") || !found || host == "" || path == "" {
		return "", fmt.Errorf("%q must be a registry/repository coordinate, such as ghcr.io/lab/cnt", coordinate)
	}
	if strings.EqualFold(host, "docker.io") && strings.Count(path, "/") != 1 {
		return "", fmt.Errorf("%q must be docker.io/<user>/<repo>: Docker Hub repositories have two parts", coordinate)
	}
	return coordinate, nil
}

// Entries returns every entry the catalog offers, merged by name with the first source winning.
//   - An unreachable source contributes nothing and is skipped, as in Lookup, even when that leaves the result empty: that is a catalog that offers nothing, not a failure.
//   - Why a source came back empty is on the source (Err, Stale), so a caller reports it once.
func (c Catalog) Entries(ctx context.Context) map[string]*Entry {
	out := map[string]*Entry{}
	reserved := map[string]bool{}
	for _, s := range c {
		found, err := s.Entries(ctx)
		if err != nil {
			continue
		}
		for name, e := range found {
			if _, taken := out[name]; !taken && !reserved[name] {
				out[name] = e
			}
		}
		for _, skipped := range s.Skipped {
			reserved[skipped.Key] = true
		}
	}
	return out
}

// DefaultDistro is the default distro named by the first source declaring one.
func (c Catalog) DefaultDistro() string {
	for _, s := range c {
		if s.Desc.DefaultDistro != "" {
			return s.Desc.DefaultDistro
		}
	}
	return ""
}

func isURL(base string) bool {
	return strings.HasPrefix(base, "http://") || strings.HasPrefix(base, "https://")
}
