package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	artifactcache "github.com/condatainer/condatainer/internal/artifact/cache"
	"github.com/condatainer/condatainer/internal/artifact/compare"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/image/producer"
	"github.com/condatainer/condatainer/internal/utils"
)

// ErrNameHeld reports a plain name held by a file that cannot move into the store.
var ErrNameHeld = errors.New("the plain name is taken")

// Promotion is what a promotion did, or would do.
type Promotion struct {
	Name string `json:"name"`
	Root string `json:"root"`
	// Promoted is the artifact that now answers to the bare name.
	Promoted Candidate `json:"promoted"`
	// Demoted are the artifacts of the layer that gave way, each where it is now,
	// in its own root's store/.
	Demoted []Candidate `json:"demoted,omitempty"`
	// Shadows is a flat copy in a farther root that this promotion now
	// overrules. It is untouched and still resolvable by identity.
	Shadows string `json:"shadows,omitempty"`
	// ShadowedBy is a different build under the name in a nearer root, which the
	// name still resolves to. Zero when it resolves to the promoted build.
	ShadowedBy Candidate `json:"shadowed_by,omitzero"`
	// AlreadyFlat reports that the requested identity already answered to the
	// name and nothing was done.
	AlreadyFlat bool `json:"already_flat,omitempty"`
}

// Promote makes one identity the artifact a bare name resolves to in one layer.
//   - within is the layer's image directories. The build is looked for only there, nearest first.
//   - It only renames, and only inside each artifact's own root.
//   - The directories count as one layer, so a nearer one of them gives the name up too.
//   - No identity leaves any reader's set, and a demoted artifact is still found by identity in store/.
//   - A nearer layer that holds the name is reported, never refused or changed.
//   - A file in the layer that holds the name and is not a build is ErrNameHeld, and nothing moves.
func Promote(name string, q IdentityQuery, within []string) (Promotion, error) {
	return promote(name, q, within, config.GetImageSearchPaths(), compare.Read)
}

func promote(name string, q IdentityQuery, within, dirs []string, read artifactReader) (Promotion, error) {
	candidate, err := ResolveIdentityIn(name, q, scan(ScanOptions{Dirs: within, Name: name}, read, nil))
	if err != nil {
		return Promotion{}, err
	}
	result := Promotion{Name: candidate.Name, Root: candidate.Root, Promoted: candidate}
	var incumbent Candidate
	var giveWay []Candidate // in a nearer directory of the layer
	flats := scan(ScanOptions{Dirs: dirs, Name: name, Flat: true}, read, nil)
	for _, root := range within {
		if root != candidate.Root && !nearer(dirs, root, candidate.Root) {
			continue
		}
		if err := flats.checkHolder(filepath.Join(root, image.EncodeArtifactName(candidate.Name)+".sqf")); err != nil {
			return Promotion{}, err
		}
	}
	for _, flat := range flats.Candidates {
		switch {
		case flat.Root == candidate.Root:
			incumbent = flat
		case !nearer(dirs, flat.Root, candidate.Root):
			if result.Shadows == "" {
				result.Shadows = flat.Path
			}
		case slices.Contains(within, flat.Root):
			giveWay = append(giveWay, flat)
		case result.ShadowedBy.Path == "" && flat.Identity != candidate.Identity:
			result.ShadowedBy = flat
		}
	}
	// The farther copy was overruled already when a nearer one held the name.
	if incumbent.Path != "" || len(giveWay) > 0 || result.ShadowedBy.Path != "" {
		result.Shadows = ""
	}

	// Checked before any rename, so a protected artifact leaves everything as it was.
	for _, flat := range giveWay {
		if err := checkMovable(flat.Path); err != nil {
			return Promotion{}, err
		}
	}
	if candidate.Layout == LayoutFlat {
		result.AlreadyFlat = len(giveWay) == 0
	} else if err := promoteLocked(&result, candidate, incumbent, read); err != nil {
		return Promotion{}, err
	}
	for _, flat := range giveWay {
		if err := demoteLocked(&result, flat, read); err != nil {
			return Promotion{}, err
		}
	}
	return result, nil
}

// checkHolder refuses a file at path, which holds a plain name, that the scan could not take as a build.
//   - It has no address to be filed under in the store, so it cannot give the name up.
func (r Report) checkHolder(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return nil // free, or the rename says what is wrong
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s is a symbolic link", ErrNameHeld, path)
	}
	for _, issue := range r.Issues {
		if issue.Path == path {
			return fmt.Errorf("%w: %s cannot be verified: %s", ErrNameHeld, path, issue.Error)
		}
	}
	return nil
}

// promoteLocked performs the renames under the bare name's producer lock, so no build claims the name meanwhile.
//   - The demotion completes first.
//   - A crash between the renames leaves both in store/ with the name free, and re-running repairs it.
//   - Staging the incumbent as a .part would leave a file GC's sweep deletes.
func promoteLocked(result *Promotion, candidate, incumbent Candidate, read artifactReader) error {
	flatPath := filepath.Join(candidate.Root, image.EncodeArtifactName(candidate.Name)+".sqf")
	guard, err := producer.AcquireLocal(flatPath)
	if err != nil {
		return err
	}
	defer guard.Release() //nolint:errcheck

	if incumbent.Path != "" {
		if err := demoteInto(result, incumbent, read); err != nil {
			return err
		}
	}
	if err := renameChecked(candidate.Path, flatPath); err != nil {
		return err
	}
	utils.ShareWithParentGroup(flatPath)
	artifactcache.Default().Forget(candidate.Path)

	result.Promoted.Path, result.Promoted.Layout = flatPath, LayoutFlat
	return nil
}

// demoteLocked demotes one flat artifact under its own producer lock.
func demoteLocked(result *Promotion, flat Candidate, read artifactReader) error {
	guard, err := producer.AcquireLocal(flat.Path)
	if err != nil {
		return err
	}
	defer guard.Release() //nolint:errcheck
	return demoteInto(result, flat, read)
}

// demoteInto demotes a flat artifact and records where it went.
func demoteInto(result *Promotion, flat Candidate, read artifactReader) error {
	path, err := demote(flat, read)
	if err != nil {
		return err
	}
	flat.Path, flat.Layout = path, LayoutStored
	result.Demoted = append(result.Demoted, flat)
	return nil
}

// SetAside moves the flat artifact at path into its root's store/, freeing the bare name, and returns where it went.
//   - A container reading it is no obstacle. A protected artifact is refused.
//   - The caller holds the bare name's producer lock.
func SetAside(path string) (string, error) {
	return demote(Candidate{Path: path, Root: filepath.Dir(path)}, compare.Read)
}

// demote moves the incumbent flat artifact into its own root's store/, and
// reports where it landed. Its identity is regenerated rather than trusted, so
// it is filed under the address it actually has.
func demote(incumbent Candidate, read artifactReader) (string, error) {
	if err := checkMovable(incumbent.Path); err != nil {
		return "", err
	}
	artifact, err := read(incumbent.Path)
	if err != nil {
		return "", fmt.Errorf("cannot demote %s: %w", incumbent.Path, err)
	}
	identity := artifact.IdentityRef()
	storeDir := filepath.Join(incumbent.Root, DirName)
	if err := utils.MkdirAllShared(storeDir); err != nil {
		return "", fmt.Errorf("cannot create store directory: %w", err)
	}
	for chars := DefaultPrefixChars; chars <= len(identity.SHA256); chars++ {
		filename, err := Filename(artifact.Name, identity, chars)
		if err != nil {
			return "", err
		}
		target := filepath.Join(storeDir, filename)
		if _, err := os.Lstat(target); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			return "", err
		}
		if err := renameChecked(incumbent.Path, target); err != nil {
			return "", err
		}
		artifactcache.Default().Forget(incumbent.Path)
		return target, nil
	}
	return "", fmt.Errorf("%w: no filename remains for %s", ErrIdentityCollision, artifact.Name)
}

// checkMovable refuses a protected artifact. One in use may move: a rename
// keeps the inode, which the container's mount and its lock both follow.
func checkMovable(path string) error {
	lock, err := image.AcquireLock(path, true)
	if errors.Is(err, image.ErrInUse) {
		return nil
	}
	if err != nil {
		return err
	}
	return lock.Close()
}

// renameChecked refuses to overwrite anything: every target here is either free
// or was just vacated under the producer lock.
func renameChecked(from, to string) error {
	if _, err := os.Lstat(to); err == nil {
		return fmt.Errorf("cannot move %s to %s: it already exists", filepath.Base(from), to)
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(from, to); err != nil {
		return fmt.Errorf("failed to move %s to %s: %w", filepath.Base(from), to, err)
	}
	return nil
}

// nearer reports whether root a is read before root b.
func nearer(dirs []string, a, b string) bool {
	return rootIndex(dirs, a) < rootIndex(dirs, b)
}

func rootIndex(dirs []string, root string) int {
	root = filepath.Clean(root)
	for i, dir := range dirs {
		if filepath.Clean(dir) == root {
			return i
		}
	}
	return len(dirs)
}
