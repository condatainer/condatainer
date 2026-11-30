package build

import (
	"context"
	"errors"
	"fmt"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/runtime/apptainer"
)

// ErrNoRootRecipe reports a container root that is not installed and that no configured source can build.
var ErrNoRootRecipe = errors.New("no recipe for the container root")

// ResolveBase returns the container root to build inside, building the
// configured default root first when none is installed. Script and Conda
// builds run inside it, so it is an implicit prerequisite, not a recipe
// #DEP:.
func ResolveBase(ctx context.Context) (string, error) {
	if path := config.FindBaseImage(); path != "" {
		return path, nil
	}
	if err := buildConfiguredRoot(ctx); err != nil {
		return "", err
	}
	path := config.FindBaseImage()
	if path == "" {
		return "", fmt.Errorf("root image build succeeded but installed nothing")
	}
	return path, nil
}

// resolveBase records the container root this build runs inside, resolving
// and building the configured default root on first use.
func (b *BuildObject) resolveBase(ctx context.Context) error {
	if b.spec.Base != "" {
		return nil
	}
	base, err := ResolveBase(ctx)
	if err != nil {
		return fmt.Errorf("cannot build %s: %w", b.spec.Image.Name, err)
	}
	b.spec.Base = base
	return nil
}

// buildConfiguredRoot builds the configured default root — config
// `default_distro`, or a source's default_distro — through the exact same
// catalog/build path every other name takes: it is an ordinary os recipe,
// not a special build type.
//   - Only a definition can be the root, since it bootstraps itself. A Conda or script build runs inside the root it would be building.
//   - So a root no source offers is refused, rather than falling back to Conda, and so is a root whose recipe is not a .def.
func buildConfiguredRoot(ctx context.Context) error {
	// Config `default_distro` wins; a source's default_distro fills in when
	// it is unset.
	cat, err := config.OpenCatalog(ctx)
	if err != nil {
		return err
	}
	config.EnsureDefaultDistro(cat)
	nameVersion := config.BaseRecipeNameFrom(cat)
	if nameVersion == "" {
		return fmt.Errorf("no default distro configured: set `default_distro`, or configure a source declaring default_distro")
	}
	if _, found, err := cat.Lookup(ctx, nameVersion); err != nil {
		return fmt.Errorf("cannot look up the root image %s: %w", nameVersion, err)
	} else if !found {
		return fmt.Errorf("%w: %s is not installed, and no configured source offers its recipe; install it, or add a source that does", ErrNoRootRecipe, nameVersion)
	}

	imagesDir, err := config.GetWritableImagesDir()
	if err != nil {
		return fmt.Errorf("no writable directory for the root image: %w", err)
	}

	obj, err := NewBuildObject(ctx, nameVersion, false, imagesDir, false)
	if err != nil {
		return fmt.Errorf("failed to resolve root recipe %s: %w", nameVersion, err)
	}
	if obj.BuildType() != BuildTypeDef {
		return fmt.Errorf("%w: the recipe for %s is not a definition (.def), and only a definition can build the container root", ErrNoRootRecipe, nameVersion)
	}
	if _, err := apptainer.Resolve(apptainer.Need{Fakeroot: true}); err != nil {
		return err
	}
	// A root image is always built locally, never submitted to a scheduler:
	// script/Conda builds waiting on it run locally too, in the same process.
	graph, err := NewBuildGraph(ctx, []*BuildObject{obj}, imagesDir, false, false)
	if err != nil {
		return fmt.Errorf("failed to plan root build %s: %w", nameVersion, err)
	}
	return graph.Run(ctx)
}
