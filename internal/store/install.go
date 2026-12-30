package store

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	artifactcache "github.com/condatainer/condatainer/internal/artifact/cache"
	"github.com/condatainer/condatainer/internal/artifact/compare"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/image/producer"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/utils"
)

var (
	ErrIdentityCollision = errors.New("overlay identity filename collision")
	ErrTransactionClosed = errors.New("store transaction is closed")
)

// BeginOptions selects the destination and lookup roots. Empty ImagesDir uses
// config.GetWritableImagesDir; nil SearchDirs uses configured image roots.
type BeginOptions struct {
	ImagesDir  string
	SearchDirs []string
	Equiv      meta.KeyRef
	// StoreOnly installs into store/ even when the bare name is free, because
	// something else is entitled to that name. An exact copy already at the flat
	// name is still adopted: this decides where a new artifact is written, not
	// what answers to the name.
	StoreOnly bool
	// ProjectDir is the images directory of the project the build is for, "" outside one.
	//   - An exact copy there is adopted, and a plain file there holds no name.
	//   - A build installed into it is filed in its store, and the directory is kept out of git.
	ProjectDir string
	// TakenToProject files a build that does not get its plain name in ProjectDir, not in ImagesDir.
	TakenToProject bool
}

// NameTaken reports whether one of dirs has a plain file for name, or cannot be checked.
func NameTaken(name string, dirs []string) bool {
	flatName := image.EncodeArtifactName(module.Normalize(name)) + ".sqf"
	for _, dir := range dirs {
		if _, err := os.Lstat(filepath.Join(dir, flatName)); !os.IsNotExist(err) {
			return true
		}
	}
	return false
}

// Transaction owns one specific target producer lock and its prepared sibling.
type Transaction struct {
	Name     string
	Identity meta.KeyRef
	Equiv    meta.KeyRef
	// Layout is where the target landed: flat when the bare name was free,
	// stored when a different identity already held it.
	Layout Layout
	// Root is the images directory containing the target, for either layout.
	Root       string
	TargetPath string
	Prepared   string
	Adopted    *Candidate
	guard      *producer.Guard
	closed     bool
	read       artifactReader
}

// Begin adopts an existing exact artifact or reserves one collision-safe store
// pathname. It never locks the whole store directory.
func Begin(name string, identity meta.KeyRef, opts BeginOptions) (*Transaction, error) {
	return begin(name, identity, opts, compare.Read)
}

func begin(name string, identity meta.KeyRef, opts BeginOptions, read artifactReader) (*Transaction, error) {
	name = module.Normalize(name)
	if name == "" {
		return nil, errors.New("overlay name is empty")
	}
	if _, err := ParseKeyRef(FormatKeyRef(identity)); err != nil {
		return nil, err
	}
	imagesDir := opts.ImagesDir
	var err error
	if imagesDir == "" {
		imagesDir, err = config.GetWritableImagesDir()
		if err != nil {
			return nil, err
		}
	} else if imagesDir != opts.ProjectDir && !utils.CanWriteToDir(imagesDir) {
		return nil, fmt.Errorf("images directory is not writable: %s", imagesDir)
	}
	dirs := opts.SearchDirs
	if dirs == nil {
		dirs = config.GetImageSearchPaths()
	}
	if !slices.Contains(dirs, imagesDir) {
		dirs = append([]string{imagesDir}, dirs...)
	}
	// The directories whose plain files hold names.
	named := dirs
	if opts.ProjectDir != "" {
		named = slices.DeleteFunc(slices.Clone(dirs), func(dir string) bool { return dir == opts.ProjectDir })
		if !slices.Contains(dirs, opts.ProjectDir) {
			dirs = append([]string{opts.ProjectDir}, dirs...)
		}
	}
	toProject := opts.ProjectDir != "" && imagesDir == opts.ProjectDir
	tx := &Transaction{Name: name, Identity: identity, Equiv: opts.Equiv, read: read}
	report := scan(ScanOptions{Dirs: dirs, Name: name}, read, nil)
	if candidate, err := ResolveIdentityIn(name, IdentityQuery{Scheme: identity.Scheme, SHA256: identity.SHA256}, report); err == nil {
		if !opts.Equiv.Empty() && candidate.Equiv != opts.Equiv {
			return nil, fmt.Errorf("existing exact identity has equivalence %s, expected %s", FormatKeyRef(candidate.Equiv), FormatKeyRef(opts.Equiv))
		}
		tx.Adopted = &candidate
		tx.closed = true
		return tx, nil
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}

	// No exact copy anywhere, so this identity has to be written. Take the bare
	// name when nothing holds it: a flat artifact answers to `exec -o`, to
	// `list`, and to every other project, so the same identity is not rebuilt
	// once per checkout. The store is the conflict destination, not the default —
	// and where a caller that has yielded the name sends this identity instead.
	if !opts.StoreOnly && !toProject {
		reserved, err := reserveFlat(tx, name, identity, opts.Equiv, imagesDir, named, read)
		if err != nil {
			return nil, err
		}
		if reserved {
			return tx, nil
		}
	}

	if opts.ProjectDir != "" && opts.TakenToProject {
		imagesDir, toProject = opts.ProjectDir, true
	}
	storeDir := filepath.Join(imagesDir, DirName)
	if err := utils.MkdirAllShared(storeDir); err != nil {
		return nil, fmt.Errorf("cannot create store directory: %w", err)
	}
	if toProject {
		if err := ignoreAll(imagesDir); err != nil {
			return nil, fmt.Errorf("cannot keep %s out of git: %w", imagesDir, err)
		}
	}
	for chars := DefaultPrefixChars; chars <= len(identity.SHA256); chars++ {
		filename, err := Filename(name, identity, chars)
		if err != nil {
			return nil, err
		}
		target := filepath.Join(storeDir, filename)
		if info, err := os.Lstat(target); err == nil {
			if !info.Mode().IsRegular() {
				continue
			}
			artifact, readErr := read(target)
			if readErr != nil {
				continue
			}
			got := keyRef(artifact.IdentityScheme, artifact.Identity)
			if got == identity && artifact.Name == name {
				candidate := candidateFromArtifact(target, imagesDir, LayoutStored, info.Size(), artifact)
				tx.Adopted, tx.closed = &candidate, true
				return tx, nil
			}
			if got.SHA256 == identity.SHA256 && got.Scheme != identity.Scheme {
				return nil, fmt.Errorf("%w: %s uses %s and %s", ErrIdentityCollision, identity.Digest(), got.Scheme, identity.Scheme)
			}
			continue
		} else if !os.IsNotExist(err) {
			return nil, err
		}
		guard, err := producer.AcquireLocal(target)
		if err != nil {
			return nil, err
		}
		if candidate, occupied, err := inspectTarget(target, imagesDir, LayoutStored, name, identity, opts.Equiv, read); err != nil {
			guard.Release() //nolint:errcheck
			return nil, err
		} else if candidate != nil {
			guard.Release() //nolint:errcheck
			tx.Adopted, tx.closed = candidate, true
			return tx, nil
		} else if occupied {
			guard.Release() //nolint:errcheck
			continue
		}
		tx.Layout, tx.Root = LayoutStored, imagesDir
		tx.TargetPath = target
		tx.Prepared = producer.PreparedPath(target, guard.Info())
		tx.guard = guard
		return tx, nil
	}
	return nil, fmt.Errorf("%w: no filename remains for %s", ErrIdentityCollision, name)
}

// ignoreAll writes a .gitignore into dir that leaves out everything in it. One already there is kept.
func ignoreAll(dir string) error {
	file, err := os.OpenFile(filepath.Join(dir, ".gitignore"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, utils.PermFile)
	if os.IsExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = file.WriteString("*\n")
	return errors.Join(err, file.Close())
}

// reserveFlat claims the bare-name target when no readable root holds that name.
//   - It reports whether it did. False means another identity holds the name, so the caller overflows to the store.
//   - Occupancy is judged across every readable root, since a nearer flat copy would shadow a new install.
//   - Anything found is a different identity, because the exact lookup over the same roots has already missed.
func reserveFlat(tx *Transaction, name string, identity, equiv meta.KeyRef, imagesDir string, dirs []string, read artifactReader) (bool, error) {
	if NameTaken(name, dirs) {
		return false, nil
	}
	flatName := image.EncodeArtifactName(name) + ".sqf"

	target := filepath.Join(imagesDir, flatName)
	guard, err := producer.AcquireLocal(target)
	if err != nil {
		return false, err
	}
	// Re-check under the lock: another writer may have taken the name between
	// the scan above and now, and the loser overflows rather than replacing it.
	candidate, occupied, err := inspectTarget(target, imagesDir, LayoutFlat, name, identity, equiv, read)
	if err != nil {
		guard.Release() //nolint:errcheck
		return false, err
	}
	if candidate != nil {
		guard.Release() //nolint:errcheck
		tx.Adopted, tx.closed = candidate, true
		return true, nil
	}
	if occupied {
		guard.Release() //nolint:errcheck
		return false, nil
	}
	tx.Layout, tx.Root = LayoutFlat, imagesDir
	tx.TargetPath = target
	tx.Prepared = producer.PreparedPath(target, guard.Info())
	tx.guard = guard
	return true, nil
}

func inspectTarget(path, root string, layout Layout, name string, identity, equiv meta.KeyRef, read artifactReader) (*Candidate, bool, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return nil, true, nil
	}
	artifact, err := read(path)
	if err != nil {
		return nil, true, nil
	}
	got := keyRef(artifact.IdentityScheme, artifact.Identity)
	if artifact.Name == name && got == identity {
		candidate := candidateFromArtifact(path, root, layout, info.Size(), artifact)
		if _, err := ParseKeyRef(FormatKeyRef(candidate.Equiv)); err != nil {
			return nil, true, nil
		}
		if !equiv.Empty() && candidate.Equiv != equiv {
			return nil, true, fmt.Errorf("existing exact identity has equivalence %s, expected %s", FormatKeyRef(candidate.Equiv), FormatKeyRef(equiv))
		}
		return &candidate, true, nil
	}
	if got.SHA256 == identity.SHA256 && got.Scheme != identity.Scheme {
		return nil, true, fmt.Errorf("%w: %s uses %s and %s", ErrIdentityCollision, identity.Digest(), got.Scheme, identity.Scheme)
	}
	return nil, true, nil
}

// Commit verifies and atomically publishes the prepared SQF, or adopts an exact
// target that appeared while the producer lock was being acquired.
func (tx *Transaction) Commit() (Candidate, error) {
	if tx == nil || tx.closed {
		if tx != nil && tx.Adopted != nil {
			return *tx.Adopted, nil
		}
		return Candidate{}, ErrTransactionClosed
	}
	defer tx.finish()
	info, err := os.Lstat(tx.Prepared)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || filepath.Ext(tx.Prepared) != ".part" {
		return Candidate{}, fmt.Errorf("invalid prepared overlay %s", tx.Prepared)
	}
	file, err := os.OpenFile(tx.Prepared, os.O_RDWR, 0)
	if err != nil {
		return Candidate{}, err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return Candidate{}, err
	}
	if err := file.Close(); err != nil {
		return Candidate{}, err
	}
	artifact, err := tx.read(tx.Prepared)
	if err != nil {
		return Candidate{}, err
	}
	identity, equiv := keyRef(artifact.IdentityScheme, artifact.Identity), keyRef(artifact.EquivScheme, artifact.Equiv)
	if artifact.Name != tx.Name || identity != tx.Identity || (!tx.Equiv.Empty() && equiv != tx.Equiv) {
		return Candidate{}, fmt.Errorf("prepared overlay does not match requested name and keys")
	}
	if _, err := ParseKeyRef(FormatKeyRef(equiv)); err != nil {
		return Candidate{}, fmt.Errorf("prepared overlay has invalid equivalence key: %w", err)
	}
	if candidate, occupied, err := inspectTarget(tx.TargetPath, tx.Root, tx.Layout, tx.Name, tx.Identity, tx.Equiv, tx.read); err != nil {
		return Candidate{}, err
	} else if candidate != nil {
		return *candidate, nil
	} else if occupied {
		return Candidate{}, fmt.Errorf("target appeared during publication: %s", tx.TargetPath)
	}
	if err := os.Rename(tx.Prepared, tx.TargetPath); err != nil {
		return Candidate{}, fmt.Errorf("failed to add overlay to the store: %w", err)
	}
	utils.ShareWithParentGroup(tx.TargetPath)
	installed, err := os.Lstat(tx.TargetPath)
	if err != nil {
		return Candidate{}, err
	}
	cacheArtifact(tx.TargetPath, artifact, installed)
	return candidateFromArtifact(tx.TargetPath, tx.Root, tx.Layout, installed.Size(), artifact), nil
}

// Reserved reports that this transaction holds a target nothing has written
// yet. False means an exact copy was adopted and there is nothing to produce.
func (tx *Transaction) Reserved() bool {
	return tx != nil && !tx.closed && tx.guard != nil
}

// Detach hands the reserved target to a producer that outlives this process, such as a scheduler job.
//   - The transaction closes without releasing the lock.
//   - The lock holds the pathname across the queue wait. The job adopts it by job ID and releases it.
//   - A job that never runs leaves a stale lock, which the next producer clears.
func (tx *Transaction) Detach(info producer.Info) error {
	if !tx.Reserved() {
		return ErrTransactionClosed
	}
	if err := producer.Overwrite(producer.Path(tx.TargetPath), info); err != nil {
		return err
	}
	tx.Prepared = producer.PreparedPath(tx.TargetPath, info)
	tx.guard.Handoff()
	tx.guard, tx.closed = nil, true
	return nil
}

// Abort removes this producer's prepared output and releases its target lock.
func (tx *Transaction) Abort() {
	if tx != nil {
		tx.finish()
	}
}

func (tx *Transaction) finish() {
	if tx.closed {
		return
	}
	os.Remove(tx.Prepared) //nolint:errcheck
	if tx.guard != nil {
		tx.guard.Release()
	} //nolint:errcheck
	tx.closed = true
}

// InstallFile copies a completed external SQF through the same transaction.
func InstallFile(name string, identity meta.KeyRef, source string, opts BeginOptions) (Candidate, error) {
	tx, err := Begin(name, identity, opts)
	if err != nil {
		return Candidate{}, err
	}
	if tx.Adopted != nil {
		return *tx.Adopted, nil
	}
	defer tx.Abort()
	in, err := os.Open(source)
	if err != nil {
		return Candidate{}, err
	}
	defer in.Close()
	out, err := utils.CreateFileWritable(tx.Prepared)
	if err != nil {
		return Candidate{}, err
	}
	if _, err = io.Copy(out, in); err != nil {
		out.Close()
		return Candidate{}, err
	}
	if err = out.Close(); err != nil {
		return Candidate{}, err
	}
	return tx.Commit()
}

func candidateFromArtifact(path, root string, layout Layout, size int64, artifact compare.Artifact) Candidate {
	return Candidate{Name: artifact.Name, Path: path, Root: root, Layout: layout, Size: size,
		Identity: keyRef(artifact.IdentityScheme, artifact.Identity), Equiv: keyRef(artifact.EquivScheme, artifact.Equiv), Created: artifact.Created}
}

func cacheArtifact(path string, artifact compare.Artifact, info os.FileInfo) {
	identity, equiv := keyRef(artifact.IdentityScheme, artifact.Identity), keyRef(artifact.EquivScheme, artifact.Equiv)
	artifactcache.Default().Merge(path, info, func(record *artifactcache.Record) {
		record.Name, record.Identity, record.Equiv, record.KeysVerified = artifact.Name,
			artifactcache.Key{Scheme: identity.Scheme, SHA256: identity.SHA256}, artifactcache.Key{Scheme: equiv.Scheme, SHA256: equiv.SHA256}, true
		record.Created = artifact.Created
	})
}
