package freeze

import (
	"context"
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/image/ext3"
	"github.com/condatainer/condatainer/internal/logging"
)

// Whiteout conventions. Which one an overlay carries is decided by the driver
// Apptainer used, not by anything CondaTainer chose:
//
//	kernel overlay   a deleted file is a char device 0:0
//	                 a replaced directory carries trusted.overlay.opaque
//	fuse-overlayfs   a deleted file is a .wh.<name> plain file
//	                 a replaced directory carries .wh..wh..opq, and often
//	                 user.fuseoverlayfs.opaque as well
const (
	whPrefix       = ".wh."
	opqMarker      = ".wh..wh..opq"
	opqXattrSuffix = "overlay.opaque" // of trusted.* and user.*
)

// Convention is the shape of the whiteouts an overlay was found to carry. It is
// recorded in the artifact as build diagnostics: nothing compares it, but the
// first person to debug a resurrected file needs to know which they are reading.
type Convention string

const (
	ConventionNone      Convention = "none"    // no deletions
	ConventionCharDev   Convention = "chardev" // kernel overlayfs
	ConventionWhiteFile Convention = "whfile"  // fuse-overlayfs
	ConventionMixed     Convention = "mixed"   // both, which one overlay can hold
)

// Translation is what the pack must do differently because of deletions.
//
// A marker file means "deleted" only in a writable upper layer; a frozen artifact
// is always a read-only lower one, where a char device 0:0 is what means it. So
// freeze rewrites deletions rather than carrying them across.
type Translation struct {
	// Exclude are paths relative to upper/ that must not be packed: the marker
	// files themselves, which have no meaning in the artifact, and the char 0:0
	// nodes inside the environment.
	Exclude []string
	// Deleted are paths relative to upper/ that need a whiteout. Each becomes a
	// mksquashfs pseudo-file definition, which puts a device node in the archive
	// without creating one on disk, so no privilege is needed.
	Deleted []string
	// Devices are whiteouts the image already holds as char 0:0 nodes, by path
	// relative to upper/. They need no definition when the pack reads the image
	// directly — mksquashfs copies the node as it stands — so they are listed
	// rather than translated. A union mount cannot: see ForUnion.
	Devices []string
	// Convention is what the source overlay used.
	Convention Convention
	// Opaque are the directories whose contents replaced a base directory's.
	Opaque []string
}

// ForUnion returns the translation a pack needs when it reads a union mount
// rather than the image itself. A union swallows every char 0:0 node, so the
// whiteouts the image held as nodes must be injected.
func (t Translation) ForUnion() Translation {
	if len(t.Devices) == 0 {
		return t
	}
	out := t
	out.Deleted = slices.Concat(t.Deleted, t.Devices)
	sort.Strings(out.Deleted)
	out.Devices = nil
	return out
}

// BaseLister answers what each of several directories holds in the base image.
// It takes them all at once because answering means entering the base container,
// and fuse-overlayfs marks every directory an overlay creates as opaque.
type BaseLister func(ctx context.Context, dirs []string) (map[string][]string, error)

// inEnv reports whether p, a path without its leading slash, is the environment's prefix or beneath it.
// No base has that prefix, so a whiteout there hides nothing, and its name would show in a directory listing.
func inEnv(p string) bool {
	return p == meta.EnvPrefix[1:] || strings.HasPrefix(p, meta.EnvPrefix[1:]+"/")
}

// Translate reads an overlay's whiteouts and returns what the pack must do.
//   - A whiteout inside the environment is left out of the artifact.
//   - The scan cannot be by filename alone: an opaque directory is a marker file on fuse-overlayfs and only an xattr on kernel overlayfs.
//   - Both are read from the raw filesystem with debugfs, so neither needs a mount or a privilege.
func Translate(ctx context.Context, imgPath string, entries []ext3.Entry, base BaseLister) (Translation, error) {
	t := Translation{Convention: ConventionNone}
	seenChar, seenFile := false, false
	opaque := map[string]bool{}

	for _, e := range entries {
		switch {
		case e.IsCharDev():
			// Already the form the artifact needs; pack it as it stands.
			seenChar = true
			if inEnv(e.Path) {
				t.Exclude = append(t.Exclude, e.Path)
				continue
			}
			t.Devices = append(t.Devices, e.Path)
		case e.Name() == opqMarker:
			seenFile = true
			t.Exclude = append(t.Exclude, e.Path)
			opaque[e.Dir()] = true
		case strings.HasPrefix(e.Name(), whPrefix):
			seenFile = true
			t.Exclude = append(t.Exclude, e.Path)
			if p := path.Join(e.Dir(), strings.TrimPrefix(e.Name(), whPrefix)); !inEnv(p) {
				t.Deleted = append(t.Deleted, p)
			}
		}
	}

	xattrOpaque, err := opaqueByXattr(ctx, imgPath, entries)
	if err != nil {
		return Translation{}, err
	}
	for _, dir := range xattrOpaque {
		if !opaque[dir] {
			seenFile = true
			opaque[dir] = true
		}
	}

	// One whiteout per base entry the upper does not itself provide. This is
	// exact against the base it was frozen against and only that one: a
	// trusted.overlay.opaque xattr would be base-independent, but mksquashfs has
	// no pseudo syntax for an xattr.
	present := map[string]bool{}
	for _, e := range entries {
		present[e.Path] = true
	}
	for dir := range opaque {
		t.Opaque = append(t.Opaque, dir)
	}
	sort.Strings(t.Opaque)

	if len(t.Opaque) > 0 {
		logging.FromContext(ctx).Debug("Resolving opaque directories against the base",
			"directories", len(t.Opaque))
		absolute := make([]string, 0, len(t.Opaque))
		for _, dir := range t.Opaque {
			absolute = append(absolute, "/"+dir)
		}
		contents, err := base(ctx, absolute)
		if err != nil {
			return Translation{}, fmt.Errorf("list base directories: %w", err)
		}
		for _, dir := range t.Opaque {
			for _, name := range contents["/"+dir] {
				p := path.Join(dir, name)
				if present[p] {
					continue // the overlay provides its own; nothing to hide
				}
				t.Deleted = append(t.Deleted, p)
			}
		}
	}

	switch {
	case seenChar && seenFile:
		t.Convention = ConventionMixed
	case seenChar:
		t.Convention = ConventionCharDev
	case seenFile:
		t.Convention = ConventionWhiteFile
	}

	sort.Strings(t.Exclude)
	sort.Strings(t.Deleted)
	sort.Strings(t.Devices)
	return t, nil
}

// pseudoEscaper escapes what ends or alters a path in a pseudo-file definition.
var pseudoEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, " ", `\ `, "\t", "\\\t")

// pseudoWhiteout renders one mksquashfs pseudo-file definition for a whiteout:
// a character device 0:0 with mode 0, which is what OverlayFS reads as "deleted".
func pseudoWhiteout(p string) string { return pseudoEscaper.Replace(p) + " c 0 0 0 0 0\n" }

// opaqueByXattr finds directories marked opaque by extended attribute rather
// than by a marker file.
func opaqueByXattr(ctx context.Context, imgPath string, entries []ext3.Entry) ([]string, error) {
	var dirs []ext3.Entry
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, e)
		}
	}
	marked, err := ext3.WithXattr(ctx, imgPath, dirs, opqXattrSuffix)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range marked {
		out = append(out, e.Path)
	}
	return out, nil
}

// ExcludeFile renders the -ef list mksquashfs reads with -wildcards: one pattern per line, relative to the archive's root.
func (t Translation) ExcludeFile() string {
	var b strings.Builder
	for _, p := range t.Exclude {
		b.WriteString(patternEscaper.Replace(p))
		b.WriteString("\n")
	}
	return b.String()
}

// PseudoFile renders the -pf definitions mksquashfs reads.
func (t Translation) PseudoFile() string {
	var b strings.Builder
	for _, p := range t.Deleted {
		b.WriteString(pseudoWhiteout(p))
	}
	return b.String()
}

// Deletions is how many whiteouts the artifact will carry, by either route: the
// ones being translated plus the ones already in the form the archive needs.
func (t Translation) Deletions() int { return len(t.Deleted) + len(t.Devices) }
