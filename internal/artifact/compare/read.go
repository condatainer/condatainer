package compare

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/key"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/image/tool"
)

// Artifact is one side of a comparison: what an image says it is, and the keys
// it can be held to. Read builds one from an image; a build can construct one
// from what it is about to produce.
type Artifact struct {
	Name string
	Type artifact.Type
	// Arch is the recorded architecture, or "noarch".
	Arch string
	// Format is the build type. Two artifacts of different formats are never
	// the same build, whatever their digests: the digests are over different
	// kinds of file.
	Format meta.BuildType
	// Identity and Equiv are recomputed from the files manifest.keys names,
	// never taken on trust from the manifest. Both carry the "sha256:" prefix,
	// which meta.KeyRef does not — cross that boundary with IdentityRef and
	// EquivRef rather than by hand.
	Identity       string
	Equiv          string
	IdentityScheme string
	EquivScheme    string
	// Dependencies is the direct adjacency list, for naming which one moved.
	Dependencies []meta.Dependency
	// Created is when the build finished, zero when none is recorded. It is no part of a comparison.
	Created time.Time

	// runtimeEnv is what the image contributes at mount time.
	runtimeEnv []meta.EnvVar
	// identity is the canonical identity model, nil for a Conda app, whose keys
	// derive directly from exports.
	identity *key.Model
	// unusable is set when the image cannot be held to a key at all.
	unusable string
}

// IdentityRef is the identity as a meta.KeyRef.
//   - An Artifact digest is "sha256:<hex>" and a meta.KeyRef holds the bare hex, so assigning one to the other directly yields a key that compares equal to nothing and fails validation.
func (a Artifact) IdentityRef() meta.KeyRef {
	return meta.KeyRef{Scheme: a.IdentityScheme, SHA256: strings.TrimPrefix(a.Identity, "sha256:")}
}

// EquivRef is the equivalence key as a meta.KeyRef. See IdentityRef.
func (a Artifact) EquivRef() meta.KeyRef {
	return meta.KeyRef{Scheme: a.EquivScheme, SHA256: strings.TrimPrefix(a.Equiv, "sha256:")}
}

// Unusable reports why the image cannot be held to a key — no manifest, an
// invalid one, none recorded, keys that do not regenerate from its own sources,
// or a runtime.json that disagrees with them — or "" when it can.
func (a Artifact) Unusable() string { return a.unusable }

// WithModel returns a holding the inputs its identity derives from, so that a difference names the input.
//   - It changes no verdict. A nil model leaves a difference named by key.
func (a Artifact) WithModel(model *key.Model) Artifact {
	a.identity = model
	return a
}

// runtimeAgrees reports why runtime.json disagrees with the regenerated identity model, or "".
//   - This is free integrity: runtime.json was never part of the hashed preimage, so an edited one cannot agree with the regenerated model.
//   - The order of the variables does not count.
//   - A Conda app has no env= lines and must therefore contribute no variables.
//   - A snapshot is not checked: it records no variables to compare with.
func (a Artifact) runtimeAgrees() string {
	if a.Format == meta.BuildTypeSnapshot {
		return ""
	}
	var recorded []meta.EnvVar
	if a.identity != nil {
		for _, e := range a.identity.Env {
			recorded = append(recorded, meta.EnvVar{Key: e.Key, Value: e.Value})
		}
	}
	live := make([]meta.EnvVar, 0, len(a.runtimeEnv))
	for _, e := range a.runtimeEnv {
		live = append(live, meta.EnvVar{Key: e.Key, Value: e.Value}) // notes are not recorded
	}
	byKey := func(x, y meta.EnvVar) int { return strings.Compare(x.Key, y.Key) }
	slices.SortStableFunc(live, byKey)
	slices.SortStableFunc(recorded, byKey)
	if slices.Equal(live, recorded) {
		return ""
	}
	return "runtime.json env does not match the manifest: " + differingKey(live, recorded)
}

// differingKey names one variable that the two lists, known to differ, disagree on.
func differingKey(live, recorded []meta.EnvVar) string {
	for _, e := range recorded {
		if !slices.Contains(live, e) {
			return e.Key
		}
	}
	for _, e := range live {
		if !slices.Contains(recorded, e) {
			return e.Key
		}
	}
	return recorded[0].Key // one list repeats a variable
}

// Read builds an Artifact from an image, in one archive extraction.
//   - Every file-backed hash is recomputed from the file manifest.keys names, not trusted.
//   - A key that does not match its own file is what verification exists to catch.
//   - An image whose runtime.json disagrees gets no keys, so no caller takes it for the recorded build.
//   - It does not prove the payload matches the keys. That needs a signature policy.
func Read(imagePath string) (Artifact, error) {
	scratch, err := config.EnsureTmpDir()
	if err != nil {
		return Artifact{}, fmt.Errorf("failed to create scratch dir: %w", err)
	}
	dir, err := os.MkdirTemp(scratch, "cnt-compare-")
	if err != nil {
		return Artifact{}, fmt.Errorf("failed to create scratch dir: %w", err)
	}
	defer os.RemoveAll(dir) //nolint:errcheck

	// One extraction, not one read per file: every archive read spawns a process.
	if err := image.ExtractDir(imagePath, "/"+meta.DirName, dir); err != nil {
		if errors.Is(err, tool.ErrFileNotFound) {
			return Artifact{}, fmt.Errorf("%s carries no CondaTainer metadata: %w", imagePath, err)
		}
		return Artifact{}, err
	}
	return fromDir(filepath.Join(dir, meta.DirName), imagePath)
}

// Reason words an error of Read for a message that names the image already.
func Reason(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "no such file"
	case errors.Is(err, tool.ErrFileNotFound):
		return "no CondaTainer metadata"
	case errors.Is(err, tool.ErrCorrupt):
		return "not a readable SquashFS image"
	case errors.Is(err, fs.ErrPermission):
		return "permission denied"
	}
	return err.Error()
}

// fromDir assembles an Artifact from an extracted /.cnt.
func fromDir(dir, imagePath string) (Artifact, error) {
	var rt meta.Runtime
	if err := readJSON(filepath.Join(dir, meta.RuntimeFileName), &rt); errors.Is(err, fs.ErrNotExist) {
		return Artifact{}, fmt.Errorf("%s: %w: %s", imagePath, tool.ErrFileNotFound, meta.RuntimePath)
	} else if err != nil {
		return Artifact{}, fmt.Errorf("%s: %w", imagePath, err)
	}
	rt.Normalize()
	if err := meta.ValidateRuntime(rt); err != nil {
		return Artifact{}, fmt.Errorf("%s: %w", imagePath, err)
	}

	artifact := Artifact{
		Name:       rt.Name,
		Type:       rt.Type,
		Arch:       rt.Platform.Arch,
		runtimeEnv: rt.Env,
	}

	var m meta.Manifest
	if err := readJSON(filepath.Join(dir, meta.FileName), &m); err != nil {
		artifact.unusable = fmt.Sprintf("%s has no readable manifest", rt.Name)
		return artifact, nil
	}
	m.Normalize()
	if err := meta.ValidateManifest(m); err != nil {
		artifact.unusable = fmt.Sprintf("%s has an invalid manifest: %v", rt.Name, err)
		return artifact, nil
	}
	artifact.Format = m.BuildType
	artifact.Dependencies = m.Dependencies
	artifact.Created = m.Build.Created

	// Imported, or built without a complete source capture. Unverifiable rather
	// than different: the question was not answered in the negative.
	if m.Keys.Identity.Empty() {
		artifact.unusable = fmt.Sprintf("%s records no keys", rt.Name)
		return artifact, nil
	}

	derived, err := key.VerifyDir(dir, m)
	if err != nil {
		artifact.unusable = fmt.Sprintf("%s: %v", rt.Name, err)
		return artifact, nil
	}
	artifact.identity = derived.IdentityModel
	if field := misstated(rt, m); field != "" {
		artifact.unusable = fmt.Sprintf("%s: runtime.json does not match the manifest: %s", rt.Name, field)
		return artifact, nil
	}
	if reason := artifact.runtimeAgrees(); reason != "" {
		artifact.unusable = fmt.Sprintf("%s: %s", rt.Name, reason)
		return artifact, nil
	}
	artifact.Identity = derived.Identity.Ref.Digest()
	artifact.Equiv = derived.Equiv.Ref.Digest()
	artifact.IdentityScheme = derived.Identity.Ref.Scheme
	artifact.EquivScheme = derived.Equiv.Ref.Scheme
	return artifact, nil
}

// misstated names what runtime.json says of the image that its manifest does not, or "".
func misstated(rt meta.Runtime, m meta.Manifest) string {
	switch {
	case rt.Name != m.Name:
		return "name"
	case rt.Type != m.Type:
		return "type"
	case rt.Platform.Arch != m.Platform.Arch:
		return "architecture"
	}
	return ""
}

func readJSON(path string, into any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("cannot read %s: %w", filepath.Base(path), err)
	}
	if err := json.Unmarshal(data, into); err != nil {
		return fmt.Errorf("cannot decode %s: %w", filepath.Base(path), err)
	}
	return nil
}
