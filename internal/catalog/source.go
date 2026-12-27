package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/registry/coord"
)

const (
	// RecipesDir and HelpersDir are the folders of a collection that hold its recipes and its helper scripts.
	RecipesDir = "recipes"
	HelpersDir = "helpers"

	// RecipeIndex and HelperIndex are the compressed index files of a collection served over HTTP.
	RecipeIndex = "index/recipes.json.gz"
	HelperIndex = "index/helpers.json.gz"

	descriptorFile = "source.json"
)

// ErrNotProvided reports that no source offers a name. It is an outcome rather
// than a failure: the caller has a fallback this package must not know about.
var ErrNotProvided = errors.New("no source provides this")

// ErrUnreadable reports a URL that refused a read or has nothing there: a wrong one, or a private repository read without a token.
var ErrUnreadable = errors.New("the URL is wrong, or the source is private")

// ErrNotFound is the ErrUnreadable of a URL that answered 404. It reads the same.
var ErrNotFound = fmt.Errorf("%w", ErrUnreadable)

// ErrOutsideSource reports a path of an index that is not below the source's folder.
var ErrOutsideSource = errors.New("the path is not inside the source")

// ErrDamaged reports a file of a source that arrived, but is not what the source serves there.
var ErrDamaged = errors.New("the answer is not the file asked for")

// ErrTokenRefused reports that a source refused its stored token, and refused
// the read without it too.
var ErrTokenRefused = errors.New("the stored token was refused")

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
	// DescriptorUnread is why source.json could not be fetched, so what it says is not known.
	// A source that answers without one leaves it nil.
	DescriptorUnread error

	// Stale is set when an index was served from cache after a fetch failed.
	// What that means — a note, or a stop — is the caller's.
	Stale bool
	// Err is set when the source could not be reached and had nothing cached.
	// It does not remove the source from the catalog, so list can say so.
	Err error
	// Skipped are the recipes this client cannot use. Each keeps its names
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
	cached map[string]*recipe.Entry
	views  map[string]map[string]*recipe.Entry // cached as each architecture sees it
}

// Entries reads what this source offers, once, as the architecture of ctx sees it.
//   - A walk or an index fetch is repeated for every lookup otherwise, and a collection does not change under a running command.
//   - A template with #PH: lists per architecture offers the lists of ArchOf(ctx). The others are shared by every architecture.
func (s *Source) Entries(ctx context.Context) (map[string]*recipe.Entry, error) {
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
	view := make(map[string]*recipe.Entry, len(s.cached))
	for name, e := range s.cached {
		view[name] = e.ForArch(arch)
	}
	if s.views == nil {
		s.views = map[string]map[string]*recipe.Entry{}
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
	entries(ctx context.Context) (map[string]*recipe.Entry, []SkippedRecipe, error)
	read(ctx context.Context, path string) ([]byte, error)
	readFresh(ctx context.Context, path string) ([]byte, error)
}

// checkPath refuses a path that leaves the source. It comes from an index, and names a file in the source and in the cache.
func checkPath(path string) error {
	if !fs.ValidPath(path) || path == "." {
		return fmt.Errorf("%w: %q", ErrOutsideSource, path)
	}
	return nil
}

// Open prepares the configured sources. A source that cannot be reached keeps
// its place with Err set, since dropping it would silently promote the next
// source's recipes under first-wins ordering.
func Open(ctx context.Context, specs []Spec, cache Cache) (Catalog, error) {
	if len(specs) == 0 {
		return nil, errors.New("no sources configured")
	}
	cat := make(Catalog, 0, len(specs))
	for _, spec := range specs {
		if spec.Base == "" {
			return nil, fmt.Errorf("source %q has no base", spec.Name)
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
		if info, err := os.Stat(filepath.Join(spec.Base, RecipesDir)); err != nil || !info.IsDir() {
			return nil, fmt.Errorf("%s has no %s directory", spec.Base, RecipesDir)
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
		if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, ErrUnreadable) {
			s.DescriptorUnread = err
		}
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
		return Descriptor{}, fmt.Errorf("decode source descriptor: %w", err)
	}
	if head.SchemaVersion != DescriptorSchemaVersion {
		hint := ""
		if head.SchemaVersion > DescriptorSchemaVersion {
			hint = "; update CondaTainer"
		}
		return Descriptor{}, fmt.Errorf("source descriptor is schema_version %d (this build reads %d)%s",
			head.SchemaVersion, DescriptorSchemaVersion, hint)
	}
	var desc Descriptor
	if err := json.Unmarshal(data, &desc); err != nil {
		return Descriptor{}, fmt.Errorf("decode source descriptor: %w", err)
	}
	if err := coord.ValidSourceURL(desc.Source); err != nil {
		return Descriptor{}, fmt.Errorf("source descriptor: %w", err)
	}
	if err := desc.OCI.normalize(); err != nil {
		return Descriptor{}, err
	}
	return desc, nil
}

func (o *OCI) normalize() error {
	o.Audience = strings.ToLower(strings.TrimSpace(o.Audience))
	if o.Audience == "" {
		o.Audience = coord.Public
	}
	if o.Audience != coord.Public && o.Audience != coord.Restricted {
		return fmt.Errorf("OCI audience must be public or restricted, got %q", o.Audience)
	}
	if strings.TrimSpace(o.Registry) == "" {
		o.Registry = ""
		return nil
	}
	var err error
	if o.Registry, err = coord.NormalizeRepository(o.Registry); err != nil {
		return fmt.Errorf("OCI registry: %w", err)
	}
	return nil
}

// Listing is one recipe a list shows.
type Listing struct {
	Entry  *recipe.Entry
	Source *Source
	// Needs is the release the recipe needs, when this client is too old for it. Such an Entry has no deps, lists or architectures.
	Needs string
}

// List returns every recipe a list shows, merged by name with the first source winning.
//   - A recipe for a newer client is listed with Needs set. One that cannot be read is not listed.
//   - A name a skipped recipe of an earlier source claims is not listed again from a later one.
//   - An unreachable source contributes nothing and is skipped, as in Lookup, even when that leaves the result empty: that is a catalog that offers nothing, not a failure.
//   - Why a source came back empty is on the source (Err, Stale), so a caller reports it once.
func (c Catalog) List(ctx context.Context) map[string]Listing {
	out := map[string]Listing{}
	var held []SkippedRecipe
	add := func(name string, l Listing) {
		if _, taken := out[name]; taken || slices.ContainsFunc(held, func(s SkippedRecipe) bool { return s.Claims(name) }) {
			return
		}
		out[name] = l
	}
	for _, s := range c {
		found, err := s.Entries(ctx)
		if err != nil {
			continue
		}
		for name, e := range found {
			add(name, Listing{Entry: e, Source: s})
		}
		for _, skipped := range s.Skipped {
			if skipped.Newer != nil {
				add(skipped.Key, Listing{Entry: skipped.Newer, Source: s, Needs: skipped.Newer.MinVersion})
			}
		}
		held = append(held, s.Skipped...)
	}
	return out
}

// Entries returns every entry a name may build: List without the recipes for a newer client.
func (c Catalog) Entries(ctx context.Context) map[string]*recipe.Entry {
	out := map[string]*recipe.Entry{}
	for name, l := range c.List(ctx) {
		if l.Needs == "" {
			out[name] = l.Entry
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
