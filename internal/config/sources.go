package config

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/credential"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/settings"
)

// defaultSource is the collection every resolution ends at. It is a default
// value rather than a fallback the resolver reaches for, so a site replaces it
// by writing its own `cnt` entry, positioned like any other.
var defaultSource = catalog.Spec{
	Name: "cnt",
	Base: "https://raw.githubusercontent.com/condatainer/cnt/main",
}

// LayeredSource is a source and the config layer that names it, DefaultLayer
// for the default `cnt`.
type LayeredSource struct {
	catalog.Spec
	Layer string
}

// DefaultLayer is the Layer of the default `cnt` when no layer names it.
const DefaultLayer = "default"

// ResolvedSources is the search order: every layer's `sources`, strongest first,
// a name already taken skipped, then the default `cnt` unless a layer names it.
func ResolvedSources() []LayeredSource {
	var out []LayeredSource
	seen := map[string]bool{}
	for _, l := range loadedLayers() {
		if !l.InConfig("sources") {
			continue
		}
		for _, spec := range decodeSourceList(l.raw("sources")) {
			if !seen[spec.Name] {
				seen[spec.Name] = true
				out = append(out, LayeredSource{Spec: spec, Layer: l.Type})
			}
		}
	}
	if !seen[defaultSource.Name] {
		out = append(out, LayeredSource{Spec: defaultSource, Layer: DefaultLayer})
	}
	return out
}

// layerSources is ResolvedSources without the layers.
func layerSources() []catalog.Spec {
	resolved := ResolvedSources()
	out := make([]catalog.Spec, len(resolved))
	for i, s := range resolved {
		out[i] = s.Spec
	}
	return out
}

// layerBinds merges the `bind` key across every layer, highest priority first,
// once each. CNT_CONFIG_BIND replaces the list and is "|"-separated.
func layerBinds() []string {
	var raw []string
	if ev := os.Getenv(settings.EnvName("bind")); ev != "" {
		raw = strings.Split(ev, "|")
	} else {
		for _, v := range loadedLayers() {
			raw = append(raw, v.GetStringSlice("bind")...)
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, b := range raw {
		if b = strings.TrimSpace(b); b != "" && !seen[b] {
			seen[b] = true
			out = append(out, b)
		}
	}
	return out
}

// DefaultSource is the collection every resolution ends at unless a layer
// names `cnt` itself.
func DefaultSource() catalog.Spec { return defaultSource }

// decodeSourceList turns the decoded YAML sequence into specs. Each
// entry is a single-key mapping, `- lab: /shared/lab/recipes`.
func decodeSourceList(raw any) []catalog.Spec {
	items, ok := raw.([]any)
	if !ok {
		return nil
	}
	var out []catalog.Spec
	for _, item := range items {
		switch v := item.(type) {
		case map[string]any:
			for name, base := range v {
				if s, ok := base.(string); ok {
					out = append(out, catalog.Spec{Name: name, Base: strings.TrimRight(s, "/")})
				}
			}
		case map[any]any:
			for name, base := range v {
				n, okN := name.(string)
				s, okS := base.(string)
				if okN && okS {
					out = append(out, catalog.Spec{Name: n, Base: strings.TrimRight(s, "/")})
				}
			}
		}
	}
	return out
}

// SelectSources restricts recipe resolution to the named configured source handles, in the order given.
//   - An empty selection leaves the configured source list unchanged.
//   - Duplicate handles are ignored after their first occurrence.
func SelectSources(names []string) error {
	if len(names) == 0 {
		return nil
	}

	configured := make(map[string]catalog.Spec, len(Global.Sources))
	available := make([]string, 0, len(Global.Sources))
	for _, source := range Global.Sources {
		configured[source.Name] = source
		available = append(available, source.Name)
	}

	selected := make([]catalog.Spec, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		source, ok := configured[name]
		if !ok || name == "" {
			return fmt.Errorf("unknown source %q (configured: %s)",
				name, strings.Join(available, ", "))
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		selected = append(selected, source)
	}

	Global.Sources = selected
	ResetCatalog()
	return nil
}

var (
	catalogMu     sync.Mutex
	catalogOpened bool
	catalogVal    catalog.Catalog
	catalogErr    error
)

// OpenCatalog opens the configured sources, once per process.
//
// Config owns which sources exist and where the cache lives; the catalog owns
// everything under that directory.
func OpenCatalog(ctx context.Context) (catalog.Catalog, error) {
	catalogMu.Lock()
	defer catalogMu.Unlock()
	if !catalogOpened {
		catalogOpened = true
		// Defensive: layerSources always leaves defaultSource in. An empty
		// catalog provides nothing, which callers already handle.
		if len(Global.Sources) > 0 {
			cache := catalog.Cache{Dir: CatalogCacheDir(), TTL: MetadataCacheTTL()}
			catalogVal, catalogErr = catalog.Open(ctx, withSourceTokens(Global.Sources), cache)
		}
	}
	return catalogVal, catalogErr
}

// withSourceTokens copies specs, giving each HTTP source the token stored for
// its URL, if any. Only when the catalog opens, so a listed source never
// carries one.
func withSourceTokens(specs []catalog.Spec) []catalog.Spec {
	files := CredentialFiles()
	out := make([]catalog.Spec, len(specs))
	for i, spec := range specs {
		out[i] = spec
		if !strings.HasPrefix(spec.Base, "https://") && !strings.HasPrefix(spec.Base, "http://") {
			continue
		}
		if found, ok := credential.Lookup(files, credential.Source, spec.Base); ok {
			out[i].Token = catalog.NewToken(found.Secret, found.Key, found.Layer)
		}
	}
	return out
}

var warnSourcesOnce sync.Once

// WarnUnreachableSources reports sources that could not be read, and recipes a
// source could not read, once per process however many names get resolved. Call
// it after the catalog has been consulted. A recipe for a newer client is not
// reported: a list marks it, and a name that needs it says so.
func WarnUnreachableSources(ctx context.Context, cat catalog.Catalog) {
	warnSourcesOnce.Do(func() {
		log := logging.FromContext(ctx)
		for _, s := range cat {
			switch {
			case s.Err != nil:
				log.Warn(fmt.Sprintf("Source %s cannot be read and is skipped: %v", s.Name, s.Err))
			case s.Stale:
				log.Warn(fmt.Sprintf("Source %s was not refreshed; its cached index is used", s.Name))
			}
			for _, skipped := range s.Skipped {
				if skipped.Newer != nil {
					continue
				}
				var bad *notation.FileError
				if errors.As(skipped.Err, &bad) {
					log.Warn(fmt.Sprintf("Source %s: %s is skipped until it is fixed:\n%s", s.Name, skipped.Key, bad.Lines()))
					continue
				}
				log.Warn(fmt.Sprintf("Source %s: %s cannot be read, so its names cannot be built: %v", s.Name, skipped.Key, skipped.Err))
			}
			if s.TokenRefused {
				log.Warn(fmt.Sprintf("Source %s refused its stored token (%s) and is read without it", s.Name, s.Token.String()))
			}
		}
	})
}

// BaseRecipeName returns the module name of the base recipe, e.g. "ubuntu24/base"
// for recipes/ubuntu24/base.def. Empty when no default distro is configured.
func BaseRecipeName() string {
	if distro := ResolvedDefaultDistro(); distro != "" {
		return distro + "/base"
	}
	return ""
}

// ErrNoDefaultDistro reports that no distro is configured and no source names one.
var ErrNoDefaultDistro = errors.New("default_distro is not set")

// RecordedDistro is what EnsureDefaultDistro did.
type RecordedDistro struct {
	Name string
	// Layer is the config layer it was saved in now, "" when it was set already or could not be saved.
	Layer string
	// Unsaved is why a distro found now holds for this process only.
	Unsaved error
}

// EnsureDefaultDistro records the default distro in config the first time one is needed, and never revises it.
//   - One is not saved while an earlier source cannot be read, since that source may name another.
//   - With nothing to take it is ErrNoDefaultDistro.
func EnsureDefaultDistro(cat catalog.Catalog) (RecordedDistro, error) {
	if d := DefaultDistro(); d != "" {
		return RecordedDistro{Name: d}, nil
	}
	name, unsure, err := SourcesDistro(cat)
	if err != nil {
		return RecordedDistro{}, err
	}
	recommendedDistro = name
	if unsure != nil {
		return RecordedDistro{Name: name, Unsaved: unsure}, nil
	}
	path, layer, err := ResolveWritableConfigPath("")
	if err == nil {
		err = SetConfigKey(path, "default_distro", name)
	}
	if err != nil {
		return RecordedDistro{Name: name, Unsaved: err}, nil
	}
	return RecordedDistro{Name: name, Layer: layer}, nil
}

// SourcesDistro is the first distro a source names, in search order.
//   - unsure says which earlier source cannot be read, and may name another.
//   - With none named err is ErrNoDefaultDistro.
func SourcesDistro(cat catalog.Catalog) (name string, unsure, err error) {
	for _, s := range cat {
		if name := s.Desc.DefaultDistro; name != "" {
			return name, unsure, nil
		}
		if err := cmp.Or(s.DescriptorUnread, s.DescriptorErr); err != nil && unsure == nil {
			unsure = SourceUnread(s, err)
		}
	}
	if unsure != nil {
		return "", nil, fmt.Errorf("%w, and %w", ErrNoDefaultDistro, unsure)
	}
	return "", nil, fmt.Errorf("%w, and no source names one", ErrNoDefaultDistro)
}

// SourceUnread says that source s cannot be read and why.
func SourceUnread(s *catalog.Source, err error) error {
	return fmt.Errorf("source %s cannot be read: %w", s.Name, err)
}

// SourceDefaultDistro returns the default distro the first source recommends,
// which may differ from the recorded one after an upstream change.
func SourceDefaultDistro(cat catalog.Catalog) string { return cat.DefaultDistro() }

// ResolvedDefaultDistro returns the configured default distro, e.g. "ubuntu24"
// — the bare-name prefix for installed overlays. Config only: it never opens
// the catalog, so offline paths like list and info stay offline.
func ResolvedDefaultDistro() string { return DefaultDistro() }

// CatalogCacheDir is where fetched index and recipe bytes are kept.
func CatalogCacheDir() string {
	dir, err := GetWritableCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "catalog")
}

// RefreshCatalogCache makes the next read of every configured source fetch again.
//   - What is cached stays to be served when a source cannot be reached.
//   - What is cached for a source no longer configured is removed.
func RefreshCatalogCache() error {
	bases := make([]string, len(Global.Sources))
	for i, s := range Global.Sources {
		bases[i] = s.Base
	}
	if err := (catalog.Cache{Dir: CatalogCacheDir()}).Expire(bases); err != nil {
		return err
	}
	ResetCatalog()
	return nil
}

// ResetCatalog drops the memoized catalog. Tests reconfigure sources between
// cases; nothing in a command run needs it.
func ResetCatalog() {
	catalogMu.Lock()
	defer catalogMu.Unlock()
	catalogOpened = false
	warnSourcesOnce = sync.Once{}
	catalogVal, catalogErr = nil, nil
}
