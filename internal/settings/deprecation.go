package settings

import (
	"fmt"
	"os"
	"strings"

	"github.com/condatainer/condatainer/internal/lifecycle"
)

// DeprecationOption adjusts a rename, a deprecation or a removal.
type DeprecationOption func(*deprecation)

type deprecation struct {
	lifecycle.Record
	migrate func(string) (string, error)
}

// DeprecatedIn is the version that made the change. It is required.
func DeprecatedIn(version string) DeprecationOption {
	return func(d *deprecation) { d.DeprecatedIn = version }
}

// RetiredIn is the version at which the old name is deleted.
func RetiredIn(version string) DeprecationOption {
	return func(d *deprecation) { d.RetiredIn = version }
}

// Migrate converts a value written under the old name into one the new key accepts.
func Migrate(fn func(old string) (string, error)) DeprecationOption {
	return func(d *deprecation) { d.migrate = fn }
}

func buildDeprecation(opts []DeprecationOption) deprecation {
	var d deprecation
	for _, opt := range opts {
		opt(&d)
	}
	return d
}

// Alias is an old name that still works as another key.
type Alias struct {
	Old string
	New string
	lifecycle.Record
	migrate func(string) (string, error)
}

// Migrate converts a value written under the old name.
func (a Alias) Migrate(text string) (string, error) {
	if a.migrate == nil {
		return text, nil
	}
	return a.migrate(text)
}

// Deprecation says a key still works but should not be used.
type Deprecation struct {
	Message string
	lifecycle.Record
}

// RetiredKey is a key that no longer exists. Its value is ignored.
type RetiredKey struct {
	Name    string
	Message string
	lifecycle.Record
}

// Renamed declares that old is the former name of this key. It is read as this key, in its own layer.
func Renamed(old string, opts ...DeprecationOption) Option {
	return func(o *options) {
		d := buildDeprecation(opts)
		o.aliases = append(o.aliases, Alias{Old: old, Record: d.Record, migrate: d.migrate})
	}
}

// Deprecated marks the key as still working but discouraged.
func Deprecated(message string, opts ...DeprecationOption) Option {
	return func(o *options) {
		d := buildDeprecation(opts)
		o.deprecated = &Deprecation{Message: message, Record: d.Record}
	}
}

// Retired declares a key that no longer exists, with what to do instead. RetiredIn is required.
func Retired(name, message string, opts ...DeprecationOption) RetiredKey {
	d := buildDeprecation(opts)
	if d.RetiredIn == "" {
		panic(fmt.Sprintf("settings: the retired key %q has no RetiredIn", name))
	}
	checkRecord(name, d.Record)
	r := RetiredKey{Name: name, Message: message, Record: d.Record}
	regMu.Lock()
	defer regMu.Unlock()
	checkNameFree(name, "")
	removed[name] = r
	return r
}

var removed = map[string]RetiredKey{}

// checkRecord panics when the lifecycle of name does not pass its check.
func checkRecord(name string, r lifecycle.Record) {
	if err := r.Check(); err != nil {
		panic(fmt.Sprintf("settings: %q: %v", name, err))
	}
}

// checkNameFree panics when name is already a key, an alias or a removed key, or shares an environment variable with one.
// except is the key that may own it.
func checkNameFree(name, except string) {
	env := EnvName(name)
	taken := func(other string) bool { return other != except && (other == name || EnvName(other) == env) }
	for other, k := range registry {
		if taken(other) {
			panic(fmt.Sprintf("settings: %q collides with the key %q", name, other))
		}
		for _, a := range k.opts.aliases {
			if k.Name != except && taken(a.Old) {
				panic(fmt.Sprintf("settings: %q collides with the old name %q of %q", name, a.Old, k.Name))
			}
		}
	}
	for other := range removed {
		if taken(other) {
			panic(fmt.Sprintf("settings: %q collides with the removed key %q", name, other))
		}
	}
}

// Deprecation returns the key's deprecation, or nil.
func (k *Key) Deprecation() *Deprecation { return k.opts.deprecated }

// Aliases returns the old names that read as this key.
func (k *Key) Aliases() []Alias {
	return append([]Alias(nil), k.opts.aliases...)
}

// LookupAlias finds the key an old name reads as.
func LookupAlias(old string) (*Key, Alias, bool) {
	regMu.RLock()
	defer regMu.RUnlock()
	for _, k := range registry {
		for _, a := range k.Aliases() {
			if a.Old == old {
				return k, a, true
			}
		}
	}
	return nil, Alias{}, false
}

// LookupRetired finds a removed key by name.
func LookupRetired(name string) (RetiredKey, bool) {
	regMu.RLock()
	defer regMu.RUnlock()
	r, ok := removed[name]
	return r, ok
}

// AllAliases returns every alias, sorted by old name.
func AllAliases() []Alias {
	var out []Alias
	for _, k := range Keys() {
		out = append(out, k.Aliases()...)
	}
	return out
}

// RetiredKeys returns every removed key.
func RetiredKeys() []RetiredKey {
	regMu.RLock()
	defer regMu.RUnlock()
	out := make([]RetiredKey, 0, len(removed))
	for _, r := range removed {
		out = append(out, r)
	}
	return out
}

// RenameMessage is the sentence that says an old name has a new one.
func (a Alias) RenameMessage() string {
	return fmt.Sprintf("%s is deprecated%s; use %s", a.Old, sinceText(a.DeprecatedIn), a.New)
}

// Message is the sentence that says a key is deprecated.
func (d Deprecation) text(name string) string {
	return fmt.Sprintf("%s is deprecated%s: %s", name, sinceText(d.DeprecatedIn), d.Message)
}

// Message is the sentence that says a key was removed.
func (r RetiredKey) Text() string {
	return fmt.Sprintf("%s was removed%s: %s", r.Name, sinceText(r.RetiredIn), r.Message)
}

func sinceText(v string) string {
	if v == "" {
		return ""
	}
	return " since " + v
}

// DeprecationText is the sentence that says a key is deprecated.
func (k *Key) DeprecationText() string {
	if k.opts.deprecated == nil {
		return ""
	}
	return k.opts.deprecated.text(k.Name)
}

// warnOnce prints a message the first time it is given in a run. Callers hold stateMu.
func warnOnce(id, message string) {
	if warned[id] {
		return
	}
	warned[id] = true
	warnFn(message)
}

// warnRemoved reports a removed key found in a layer or the environment. Callers hold stateMu.
func warnRemoved() {
	regMu.RLock()
	names := make([]RetiredKey, 0, len(removed))
	for _, r := range removed {
		names = append(names, r)
	}
	regMu.RUnlock()
	for _, r := range names {
		for _, l := range layers {
			_, isText := l.Text(r.Name)
			_, isList := l.List(r.Name)
			if isText || isList {
				warnOnce("removed|"+r.Name+"|"+l.Name(), fmt.Sprintf("%s in the %s config; its value is ignored", r.Text(), l.Name()))
			}
		}
		if os.Getenv(EnvName(r.Name)) != "" {
			warnOnce("removed|env|"+r.Name, fmt.Sprintf("%s is set; %s", EnvName(r.Name), strings.TrimPrefix(r.Text(), r.Name+" ")))
		}
	}
}

// Unregister removes keys and removed names. It is for tests that declare their own.
func Unregister(names ...string) {
	regMu.Lock()
	defer regMu.Unlock()
	for _, n := range names {
		delete(registry, n)
		delete(removed, n)
	}
}

// Names returns every registered key name and removed name.
func Names() []string {
	regMu.RLock()
	defer regMu.RUnlock()
	out := make([]string, 0, len(registry)+len(removed))
	for n := range registry {
		out = append(out, n)
	}
	for n := range removed {
		out = append(out, n)
	}
	return out
}
