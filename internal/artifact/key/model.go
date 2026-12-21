// Package key derives and verifies immutable artifact identity and equivalence keys.
// Canonical recipe-key preimages are generated in memory and never stored as files.
package key

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact"
)

// Kind identifies a model's semantic role for validation. It is not serialized;
// the scheme stored with the SHA distinguishes identity from equivalence.
type Kind string

const (
	// KindIdentity answers "which exact build is this?" and moves when
	// anything about the build inputs changes.
	KindIdentity Kind = "identity"
	// KindEquiv answers "may this substitute for what I asked for?" and moves
	// only when the artifact would behave differently for the asker.
	KindEquiv Kind = "equiv"
)

// ErrInvalid reports a key model that does not satisfy the grammar.
var ErrInvalid = errors.New("invalid key model")

// DigestPrefix is how a key preimage spells a hash inline.
const DigestPrefix = "sha256:"

// EnvValue is one #ENV: contribution, with {prefix} left unsubstituted.
type EnvValue struct {
	Key   string
	Value string
}

// PlaceholderValue is one selected #PH: value.
type PlaceholderValue struct {
	Name  string
	Value string
}

// InputValue is one #INPUT: input: the name the recipe gave it and the digest
// of the bytes that arrived. The URL never appears — the same file fetched from
// a mirror, or through a per-user vendor link, is the same input.
type InputValue struct {
	Name   string
	Digest string
}

// DependencyValue is one dependency line. What the fields mean is per-kind and decided
// elsewhere; here they are opaque space-free tokens, which is what lets identity
// and equivalence use the same line shape for different content.
type DependencyValue struct {
	Type   artifact.Type
	Fields []string
}

// text renders the dependency as it appears after "dep=".
func (d DependencyValue) text() string {
	return string(d.Type) + " " + strings.Join(d.Fields, " ")
}

// Model is one canonical identity or equivalence model. Fields are written in this
// order — type, arch, env, recipe, from, input, ph, dep — and repeated keys sort within
// their own group, except from, which keeps stage order. No key preimage carries a name or a prefix: a key describes
// what was built, and the name is what it was called.
type Model struct {
	Kind Kind
	Type artifact.Type
	// Arch is the image's architecture, or noarch. Identity models only: a build for
	// another machine is another build, but one that substitutes for the same request.
	Arch string
	Env  []EnvValue
	// Recipe is the digest of the recipe body, empty for a build with no recipe.
	Recipe string
	// From holds the digest of each definition stage's upstream image, in stage
	// order. Identity models only: the references as written are already inside
	// the recipe, so this adds which bytes they meant that day.
	From []string
	// Inputs are the #INPUT: inputs the build fetched, by name and digest.
	// Identity models only: a re-cut upstream file makes a different build, but
	// not one that stops substituting for what a recipe asks for.
	Inputs       []InputValue
	Placeholders []PlaceholderValue
	Deps         []DependencyValue
}

// Marshal renders the canonical preimage in canonical form, sorting each group. The bytes it
// returns are the key's preimage, so two models with the same content marshal
// identically however their fields were ordered on the way in.
func Marshal(r Model) ([]byte, error) {
	if err := validate(r); err != nil {
		return nil, err
	}

	env := append([]EnvValue(nil), r.Env...)
	sort.Slice(env, func(i, j int) bool { return env[i].Key < env[j].Key })
	src := append([]InputValue(nil), r.Inputs...)
	sort.Slice(src, func(i, j int) bool { return src[i].Name < src[j].Name })
	ph := append([]PlaceholderValue(nil), r.Placeholders...)
	sort.Slice(ph, func(i, j int) bool { return ph[i].Name < ph[j].Name })
	deps := append([]DependencyValue(nil), r.Deps...)
	sort.SliceStable(deps, func(i, j int) bool { return deps[i].text() < deps[j].text() })

	var sb strings.Builder
	fmt.Fprintf(&sb, "type=%s\n", r.Type)
	if r.Arch != "" {
		fmt.Fprintf(&sb, "arch=%s\n", r.Arch)
	}
	for _, e := range env {
		fmt.Fprintf(&sb, "env=%s=%s\n", e.Key, e.Value)
	}
	if r.Recipe != "" {
		fmt.Fprintf(&sb, "recipe=%s\n", r.Recipe)
	}
	for _, from := range r.From {
		fmt.Fprintf(&sb, "from=%s\n", from)
	}
	for _, s := range src {
		fmt.Fprintf(&sb, "input=%s=%s\n", s.Name, s.Digest)
	}
	for _, p := range ph {
		fmt.Fprintf(&sb, "ph=%s=%s\n", p.Name, p.Value)
	}
	for _, d := range deps {
		fmt.Fprintf(&sb, "dep=%s\n", d.text())
	}
	return []byte(sb.String()), nil
}

// valueFromModel renders a validated canonical model and hashes those bytes
// under the scheme that selected its fields.
func valueFromModel(scheme Scheme, model Model) (Value, error) {
	preimage, err := Marshal(model)
	if err != nil {
		return Value{}, err
	}
	return value(scheme, preimage), nil
}

// Digest returns the SHA-256 of data in the form a canonical model writes it inline.
func Digest(data []byte) string { return DigestPrefix + Sum(data) }

// Sum returns the bare lowercase hex SHA-256, which is what sha256sum prints and
// what manifest.keys stores.
func Sum(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ValidDigest reports whether s is a well-formed inline digest, sha256: followed
// by 64 lowercase hex characters.
func ValidDigest(s string) bool {
	rest, ok := strings.CutPrefix(s, DigestPrefix)
	if !ok || len(rest) != 2*sha256.Size {
		return false
	}
	for _, c := range rest {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// validate reports whether r can be rendered: a known kind, a type that can hold
// models, and field text that survives the round trip.
func validate(r Model) error {
	switch r.Kind {
	case KindIdentity, KindEquiv:
	default:
		return fmt.Errorf("%w: unknown kind %q", ErrInvalid, r.Kind)
	}
	if err := validSubjectType(r.Type); err != nil {
		return err
	}
	if r.Arch != "" && (r.Kind != KindIdentity || !validToken(r.Arch)) {
		return fmt.Errorf("%w: arch %q belongs to identity only, as one token", ErrInvalid, r.Arch)
	}
	if len(r.From) > 0 && r.Kind != KindIdentity {
		return fmt.Errorf("%w: from belongs to identity only", ErrInvalid)
	}
	if len(r.Inputs) > 0 && r.Kind != KindIdentity {
		return fmt.Errorf("%w: input belongs to identity only", ErrInvalid)
	}

	seenEnv := make(map[string]bool, len(r.Env))
	for _, e := range r.Env {
		if !validToken(e.Key) || strings.Contains(e.Key, "=") {
			return fmt.Errorf("%w: %q is not a usable env key", ErrInvalid, e.Key)
		}
		if !validValue(e.Value) {
			return fmt.Errorf("%w: env %s has an unusable value %q", ErrInvalid, e.Key, e.Value)
		}
		if seenEnv[e.Key] {
			return fmt.Errorf("%w: env %s appears more than once", ErrInvalid, e.Key)
		}
		seenEnv[e.Key] = true
	}

	if r.Recipe != "" && !ValidDigest(r.Recipe) {
		return fmt.Errorf("%w: recipe %q is not a sha256 digest", ErrInvalid, r.Recipe)
	}

	// A digest when the upstream resolved, a bare marker when it did not — the
	// same shape dependency fields use.
	for _, from := range r.From {
		if !validToken(from) {
			return fmt.Errorf("%w: %q is not a usable from value", ErrInvalid, from)
		}
		if strings.HasPrefix(from, DigestPrefix) && !ValidDigest(from) {
			return fmt.Errorf("%w: from %q is not a sha256 digest", ErrInvalid, from)
		}
	}

	seenInput := make(map[string]bool, len(r.Inputs))
	for _, s := range r.Inputs {
		if !validToken(s.Name) || strings.Contains(s.Name, "=") {
			return fmt.Errorf("%w: %q is not a usable input name", ErrInvalid, s.Name)
		}
		if !ValidDigest(s.Digest) {
			return fmt.Errorf("%w: input %s has digest %q, not a sha256 digest", ErrInvalid, s.Name, s.Digest)
		}
		if seenInput[s.Name] {
			return fmt.Errorf("%w: input %s appears more than once", ErrInvalid, s.Name)
		}
		seenInput[s.Name] = true
	}

	seenPH := make(map[string]bool, len(r.Placeholders))
	for _, p := range r.Placeholders {
		if !validToken(p.Name) || strings.Contains(p.Name, "=") {
			return fmt.Errorf("%w: %q is not a usable placeholder name", ErrInvalid, p.Name)
		}
		if !validValue(p.Value) {
			return fmt.Errorf("%w: placeholder %s has an unusable value %q", ErrInvalid, p.Name, p.Value)
		}
		if seenPH[p.Name] {
			return fmt.Errorf("%w: placeholder %s appears more than once", ErrInvalid, p.Name)
		}
		seenPH[p.Name] = true
	}

	// Repeated dependency lines are kept, not collapsed: a recipe that mounted
	// two inputs which happen to be equivalent says so twice.
	for _, d := range r.Deps {
		if err := validDepType(d.Type); err != nil {
			return fmt.Errorf("%w (dependency)", err)
		}
		if len(d.Fields) == 0 {
			return fmt.Errorf("%w: dependency %s carries no fields", ErrInvalid, d.Type)
		}
		for _, f := range d.Fields {
			if !validToken(f) {
				return fmt.Errorf("%w: %q is not a usable dependency field", ErrInvalid, f)
			}
			if strings.HasPrefix(f, DigestPrefix) && !ValidDigest(f) {
				return fmt.Errorf("%w: %q is not a sha256 digest", ErrInvalid, f)
			}
		}
	}
	return nil
}

// validSubjectType reports whether an artifact type can be what a record
// describes. Every type can.
func validSubjectType(t artifact.Type) error {
	switch t {
	case artifact.TypeApp, artifact.TypeData, artifact.TypeOS:
		return nil
	default:
		return fmt.Errorf("%w: unknown type %q", ErrInvalid, t)
	}
}

// validDepType reports whether an artifact type can appear on a dep line.
func validDepType(t artifact.Type) error {
	switch t {
	case artifact.TypeApp, artifact.TypeData, artifact.TypeOS:
		return nil
	default:
		return fmt.Errorf("%w: unknown type %q", ErrInvalid, t)
	}
}

// validToken reports whether s can stand as a space-free field.
func validToken(s string) bool {
	if s == "" {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r == 0x7f })
}

// validValue reports whether s can stand as the tail of a key=value line: it may
// contain spaces and '=', but not a line break, a control character, or edge
// whitespace that a reader would have to guess about.
func validValue(s string) bool {
	if s != strings.TrimSpace(s) {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f })
}
