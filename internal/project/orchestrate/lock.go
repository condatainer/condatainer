// Package orchestrate composes internal/project and internal/project/lock
// steps that a caller — `cmd/project.go`'s `project lock`, and the
// dashboard's project creation — needs run in a fixed sequence. It exists as its
// own package because internal/project/publish already imports
// internal/project (for LookupAt/LookupLocal), so internal/project itself
// can never import internal/project/publish back without a cycle; this
// package sits above both instead.
package orchestrate

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/project/publish"
)

// LockOptions tunes Lock. Empty today — a placeholder so this function's
// signature does not need to change if it later grows an option.
type LockOptions struct{}

// LockResult is what one `project lock` run produced, for the caller to
// report however it likes — CLI text, JSON, or an SSE stream.
type LockResult struct {
	Root    string
	Current *lock.Lock
	Pinned  []*lock.Pinned
	Failed  []error
	// Repaired are the pins whose records were written again.
	Repaired []string
	Scanned  *lock.ScanResult
	// Verified is the verification of Current as the run left it. The caller reports from it instead of verifying again.
	Verified *lock.Verified
	// Upstream maps a vendored artifact to the repository recordUpstream
	// found already serving its exact identity, for display.
	Upstream map[string]string
	// UnpublishedFrozenEnv lists pinned frozen-environment artifacts with no
	// recorded remote yet — noteUnpublished's old condition, minus the
	// printing.
	UnpublishedFrozenEnv []string
	// ChangedFiles are the project files that differ from their pins, which are kept.
	ChangedFiles []string
	// WritableOverlays are the writable overlays helpers use, which no pin can cover.
	WritableOverlays []string
	// UnpinnedHelperOverlays and ManualPinUsage are project's two
	// usageIndex-derived signals: overlays a helper has used but nobody has
	// pinned, and which helpers are recorded using each manual pin.
	UnpinnedHelperOverlays []string
	ManualPinUsage         map[string][]string
	// NotBuiltHere are the pins whose recipe does not build on this machine's
	// architecture, so nothing was pinned for it.
	NotBuiltHere []string
	// Dropped are the pins the run removed because no script declares them.
	Dropped []DroppedPin
}

// DroppedPin is a pin that was removed. Name and Identity are empty when its records cannot be read.
type DroppedPin struct {
	Request  string
	Name     string
	Identity meta.KeyRef
}

// Lock creates or updates root's lock from its #DEP: declarations: scan,
// reconcile, repair, pin, derive the base, and report.
func Lock(ctx context.Context, root string, opts LockOptions) (*LockResult, error) {
	current, held, err := lock.LoadForWrite(ctx, root)
	if err != nil {
		return nil, err
	}
	defer held.Close() //nolint:errcheck
	scanned, err := lock.Scan(root, lock.ScanOptions{})
	if err != nil {
		return nil, err
	}
	if err := refuseUnread(scanned); err != nil {
		return nil, err
	}
	current.AddArch(meta.NativeArch())
	dropped := stalePins(root, current, scanned)
	unpinned := lock.Reconcile(root, current, scanned)
	repaired, failed := lock.Repair(root, current, lock.PinOptions{})
	if err := lock.Publish(root, current); err != nil {
		return nil, err
	}

	// Pinning is what makes this a lock rather than a scan: a declaration
	// names what is needed, and the lock has to say which exact build
	// answers it.
	pinned, notPinned := lock.PinAll(root, current, unpinned, lock.PinOptions{})
	failed = append(failed, notPinned...)
	upstream := map[string]string{}
	for _, p := range pinned {
		for artifact, remote := range RecordUpstream(ctx, root, current, p) {
			upstream[artifact] = remote
		}
	}
	// Every project's root is pinned, unconditionally — there is no closure
	// to walk deciding whether one is needed. A manual `project
	// set-distro` override is left alone.
	if basePinned, err := lock.DeriveBase(root, current, config.ResolvedDefaultDistro(), lock.PinOptions{}); err != nil {
		failed = append(failed, err)
	} else if basePinned != nil {
		for artifact, remote := range RecordUpstream(ctx, root, current, basePinned) {
			upstream[artifact] = remote
		}
		pinned = append(pinned, basePinned)
	}
	unpublished := project.UnpublishedFrozenEnv(current, pinned)
	if len(pinned) > 0 {
		if err := lock.Publish(root, current); err != nil {
			return nil, err
		}
	}

	unpinnedOverlays, err := project.UnpinnedHelperOverlays(root, current)
	if err != nil {
		return nil, err
	}
	usage, err := project.ManualPinUsage(root, current)
	if err != nil {
		return nil, err
	}

	writable, err := project.WritableOverlays(root)
	if err != nil {
		return nil, err
	}

	var notBuiltHere []string
	verified, _ := lock.Verify(root, current)
	for _, gap := range verified.Select(current, meta.NativeArch()).Gaps {
		if gap.Excluded {
			notBuiltHere = append(notBuiltHere, gap.String())
		}
	}

	return &LockResult{
		Root: root, Current: current, Pinned: pinned, Failed: failed, Repaired: repaired, Scanned: scanned, Verified: verified,
		Upstream: upstream, UnpublishedFrozenEnv: unpublished,
		ChangedFiles:           project.ChangedFiles(root, current, verified),
		WritableOverlays:       writable,
		UnpinnedHelperOverlays: unpinnedOverlays, ManualPinUsage: usage,
		NotBuiltHere: notBuiltHere, Dropped: dropped,
	}, nil
}

// refuseUnread is the refusal to lock a project with files that cannot be read, or nil when there are none.
func refuseUnread(scanned *lock.ScanResult) error {
	unread := scanned.Unread()
	if len(unread) == 0 {
		return nil
	}
	var out strings.Builder
	out.WriteString("the lock was not changed, because these files may be scripts and cannot be read:")
	for _, f := range unread {
		fmt.Fprintf(&out, "\n  %s: %s", f.Script, strings.TrimPrefix(f.Reason, "cannot be read: "))
	}
	out.WriteString("\nto leave a file out: `condatainer project ignore <path>`")
	return errors.New(out.String())
}

// stalePins are the pins of l that no script declares, with the build each names.
func stalePins(root string, l *lock.Lock, scanned *lock.ScanResult) []DroppedPin {
	keys := lock.StalePins(l, scanned)
	if len(keys) == 0 {
		return nil
	}
	verified, _ := lock.Verify(root, l)
	var out []DroppedPin
	for _, key := range keys {
		pin, dropped := l.Pins[key], DroppedPin{Request: key}
		artifact, ok := pin.For(meta.NativeArch())
		if !ok {
			artifact = pin.Paths()[0]
		}
		if entry, ok := verified.Entries[artifact]; ok {
			dropped.Name, dropped.Identity = entry.Manifest.Name, entry.Identity
		}
		out = append(out, dropped)
	}
	return out
}

// RecordUpstream adds a fetch location for the pinned artifact when its own recipe collection already publishes it at the same identity, and reports it.
//   - It mutates the lock; Publish persists it.
//   - `project pin`, `project set-distro` and Init call it too.
//   - It never fails the pin: locking works offline, and an absent remote costs a rebuild.
func RecordUpstream(ctx context.Context, root string, l *lock.Lock, pinned *lock.Pinned) map[string]string {
	cat, err := config.OpenCatalog(ctx)
	if err != nil {
		logging.FromContext(ctx).Debug("no catalog, so no upstream locations were recorded", "err", err)
		return nil
	}
	found := publish.Upstream(ctx, root, []string{pinned.Artifact}, cat)
	shown := make(map[string]string, len(found))
	for artifact, remotes := range found {
		for _, remote := range remotes {
			if err := l.AddRemote(artifact, remote); err != nil {
				logging.FromContext(ctx).Debug("could not record an upstream location", "overlay", artifact, "err", err)
				continue
			}
			shown[artifact] = remote.Repository
		}
	}
	return shown
}
