package project

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/runtime/container"
)

// ResolveSnapshot resolves, through the lock, the env.sqf under the writable .img at img, which need not exist.
//   - It returns nil when the lock pins nothing there and no environment snapshot is there.
//   - A pinned one that is changed or missing is unresolved, as any pinned file is.
//   - One with no pin is mounted and marked.
func (s *Standing) ResolveSnapshot(ctx context.Context, img string) (*Resolution, error) {
	img, err := filepath.Abs(img)
	if err != nil {
		return nil, err
	}
	request, reason := s.Declare(container.SnapshotPath(img), "", "")
	if reason != "" {
		return nil, errors.New(reason)
	}
	if _, _, pinned := lock.MatchPinFor(s.Lock, nil, request, ""); !pinned && container.LookupSnapshot(img).Path == "" {
		return nil, nil
	}
	return Resolve(ctx, s.Root, s.Lock, []lock.Request{request}, ResolveOptions{LiveResolve: true, Uncached: true})
}
