package build

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/capsule"
	"github.com/condatainer/condatainer/internal/artifact/key"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/store"
)

// generateKeys derives both keys for what this build produced. A locked rebuild
// derives with the schemes its lock recorded, not the current pair: comparison
// rejects two different schemes before looking at content, so a newer scheme would
// make every existing lock fail to restore for a reason that says nothing about
// the artifact.
func (b *BuildObject) generateKeys() (key.Derived, error) {
	manifest := b.Manifest()
	if b.locked && !b.lockedKeys.Identity.Empty() {
		manifest.Keys = b.lockedKeys
		return key.Regenerate(manifest, b.keySources())
	}
	return key.Generate(manifest, b.keySources())
}

// deriveKeys computes the scheme-backed identity and equivalence once every source
// and dependency input is known: before a recipe runs, and after a Conda install.
func (b *BuildObject) deriveKeys(ctx context.Context) error {
	if b.spec.Source.Conda != nil {
		b.keysFromSources(ctx)
		return nil
	}
	return b.deriveRecipeKeys(ctx)
}

// keysFromSources derives Conda keys from the two captured canonical exports. A
// failed capture leaves both keys absent, preserving the existing unrecorded
// behavior rather than making a half-claim.
func (b *BuildObject) keysFromSources(ctx context.Context) {
	b.keys = meta.Keys{}
	derived, err := b.generateKeys()
	if err != nil {
		logging.FromContext(ctx).Warn("Conda environment recorded without keys",
			"name", b.spec.Image.Name, "reason", err)
		return
	}
	b.keys = derived.Keys()
}

// recipeKeyArtifact assembles the key inputs of a recipe-backed build.
//   - One spelling, used both to derive the real keys and to predict the identity.
//   - A second construction of the same inputs is a second preimage, and two preimages that drift produce two identities for one artifact.
func (b *BuildObject) recipeKeyArtifact(ctx context.Context) (key.Artifact, bool, error) {
	recipe, ok := b.spec.Source.RecipeFile()
	if !ok {
		return key.Artifact{}, false, nil
	}
	deps, err := b.dependencyKeys(ctx)
	if err != nil {
		return key.Artifact{}, false, err
	}
	return key.Artifact{
		Name:         b.spec.Image.Name,
		Type:         b.spec.Image.Type,
		Arch:         b.spec.platform().Arch,
		Env:          b.spec.Image.Env,
		Recipe:       recipe.Data,
		Placeholders: b.spec.Source.Placeholders,
		Vars:         b.spec.Source.Vars,
		Deps:         deps,
		From:         b.spec.Source.UpstreamDigests(),
		Inputs:       b.spec.Source.Inputs,
	}, true, nil
}

// deriveRecipeKeys freezes dependency adjacency, derives both keys from the
// manifest and recipe, and composes the rebuild-source capsule.
func (b *BuildObject) deriveRecipeKeys(ctx context.Context) error {
	artifact, ok, err := b.recipeKeyArtifact(ctx)
	if err != nil || !ok {
		return err
	}
	if i := slices.Index(b.depOverlays, ""); i >= 0 {
		return fmt.Errorf("dependency %s of %s is not installed", b.spec.Dependencies[i], b.spec.Image.Name)
	}

	b.dependencies, b.provenanceComplete = key.Manifest(artifact)
	b.keys = meta.Keys{}
	derived, err := b.generateKeys()
	if err != nil {
		return fmt.Errorf("refusing to pack %s: %w", b.spec.Image.Name, err)
	}
	b.keys = derived.Keys()
	return b.composeCapsule()
}

func (b *BuildObject) keySources() key.Sources {
	sources := make(key.Sources)
	for _, file := range b.embedded {
		if file.isSource {
			sources[file.Name] = file.Data
		}
	}
	return sources
}

// composeCapsule embeds the closure this artifact was built from, by union from its dependencies' own images.
//   - Only data has dependencies, so only data has one.
//   - Completeness is the manifest's, corrected by what the capsule found: an unrecorded dependency anywhere below makes everything above it incomplete.
func (b *BuildObject) composeCapsule() error {
	if len(b.dependencies) == 0 {
		return nil
	}

	deps := make([]capsule.Dep, 0, len(b.dependencies))
	for _, dep := range b.dependencies {
		// The image whose keys were recorded, never a second lookup of its name.
		deps = append(deps, capsule.Dep{Name: dep.Name, Identity: dep.Identity, ImagePath: b.depImagePaths[dep.Name]})
	}

	complete, err := capsule.Compose(b.ws.MetaDir, deps)
	if err != nil {
		return err
	}
	if b.provenanceComplete != nil && *b.provenanceComplete {
		b.provenanceComplete = &complete
	}
	return nil
}

// dependencyKeys reads what each direct dependency's image says about itself.
//
//   - It records the images it read, so the recipe is run with the ones the keys describe.
//   - An edge records the name the dependency's own manifest declares, never the
//     string that located it: a path is machine-local and could not match its child.
//   - An image with no manifest contributes its name alone, marked unrecorded. One
//     that is not installed does too, unless the plan knows what it will be.
//   - An image that cannot be read is an error.
func (b *BuildObject) dependencyKeys(ctx context.Context) ([]key.Dep, error) {
	if len(b.spec.Dependencies) == 0 {
		return nil, nil
	}
	paths, err := dependencyOverlays(b.spec.Dependencies)
	if err != nil {
		return nil, err
	}

	b.depOverlays = paths
	b.depImagePaths = make(map[string]string, len(paths))
	out := make([]key.Dep, 0, len(paths))
	for i, raw := range b.spec.Dependencies {
		// A path is recognized before it is parsed: ParseDep succeeds on one and
		// normalizes it into a name that names nothing.
		requested := raw
		if !module.IsPathDep(raw) {
			parsed, err := module.ParseDep(raw)
			if err != nil {
				return nil, fmt.Errorf("dependency %s: %w", raw, err)
			}
			requested = parsed.NameVersion()
		}
		dep := key.Dep{Name: requested, Type: artifact.TypeApp}

		if paths[i] == "" {
			if planned, ok := b.plannedDeps[requested]; ok {
				dep = key.Dep{Name: planned.Name, Type: planned.Type, Equiv: planned.Equiv}
			}
			out = append(out, dep)
			continue
		}
		manifest, err := meta.ReadManifest(paths[i])
		switch {
		case errors.Is(err, meta.ErrNoManifest):
			logging.FromContext(ctx).Debug("dependency carries no scheme-backed keys", "dep", requested)
		case err != nil:
			return nil, fmt.Errorf("cannot read dependency %s: %w", requested, err)
		default:
			dep = key.Dep{Name: manifest.Name, Type: manifest.Type, Identity: manifest.Keys.Identity, Equiv: manifest.Keys.Equiv}
		}
		b.depImagePaths[dep.Name] = paths[i]
		out = append(out, dep)
	}
	return out, nil
}

// ErrNoPrediction reports that this build's identity cannot be known before it
// runs. It is never a failure: the caller builds, and the identity is derived
// from what was produced.
var ErrNoPrediction = errors.New("identity cannot be predicted before the build")

// PredictIdentity computes the identity this build will produce, without producing it: --store files by identity, and answering "already installed" after the build costs the whole build.
//   - Call it once dependencies are resolved and #INPUT: files are fetched; every other input is known beforehand.
//   - A prediction is acted on only when it matches something installed, so a wrong one costs a build that publication then adopts.
func (b *BuildObject) PredictIdentity(ctx context.Context) (meta.KeyRef, error) {
	if b.spec.Source.Conda != nil {
		return b.predictCondaIdentity(ctx)
	}
	artifact, ok, err := b.recipeKeyArtifact(ctx)
	if err != nil {
		return meta.KeyRef{}, fmt.Errorf("%w: %w", ErrNoPrediction, err)
	}
	if !ok {
		return meta.KeyRef{}, ErrNoPrediction
	}

	// A copy, never b's own fields: prediction must leave the build exactly as it
	// found it, and deriveRecipeKeys sets these for real once the build is done.
	manifest := b.Manifest()
	manifest.Dependencies, manifest.ProvenanceComplete = key.Manifest(artifact)
	manifest.Keys = meta.Keys{}

	derived, err := key.Generate(manifest, b.keySources())
	if err != nil {
		return meta.KeyRef{}, fmt.Errorf("%w: %v", ErrNoPrediction, err)
	}
	return derived.Identity.Ref, nil
}

// InstalledAt reports where an identity of this build's name is already
// installed, flat or in a store, across every readable images directory.
func (b *BuildObject) InstalledAt(identity meta.KeyRef) (string, bool) {
	if identity.Empty() {
		return "", false
	}
	candidate, _, err := store.ResolveIdentity(b.spec.Image.Name,
		store.IdentityQuery{Scheme: identity.Scheme, SHA256: identity.SHA256}, nil)
	if err != nil {
		return "", false
	}
	return candidate.Path, true
}

// skipIfInstalled reports whether this build's product is already installed, deciding by identity rather than by name.
//   - Only under storeOverflow.
//   - Without it the bare name is the address, and the name check has already answered; with it the name is expected to be taken and says nothing about whether this exact build exists.
func (b *BuildObject) skipIfInstalled(ctx context.Context) bool {
	if !b.storeOverflow {
		return false
	}
	identity, err := b.PredictIdentity(ctx)
	if err != nil {
		logging.FromContext(ctx).Debug("building without a predicted identity",
			"name", b.spec.Image.Name, "reason", err)
		return false
	}
	path, found := b.InstalledAt(identity)
	if !found {
		return false
	}
	logging.FromContext(ctx).Info("This exact build of "+b.spec.Image.Name+" is already installed"+config.LayerNote(path), "kind", "note")
	return true
}
