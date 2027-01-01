package freeze

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"runtime"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact/key"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/image/squashfs"
	"github.com/condatainer/condatainer/internal/image/tool"
	execpkg "github.com/condatainer/condatainer/internal/runtime/exec"
	"github.com/condatainer/condatainer/internal/utils"
)

// TreeIdentity hashes the payload of a packed artifact into its payload key.
//   - It reads the finished .sqf, not the overlay, so the key describes what the archive holds.
//   - The walk is this binary's own `_payload_key`, run inside the mount's job.
//   - It is the code a build keys its payload with, and needs no host find or sha256sum.
func TreeIdentity(ctx context.Context, artifact string) (meta.KeyRef, error) {
	squashfuse, err := FindSquashfuse()
	if err != nil {
		return meta.KeyRef{}, err
	}
	self, err := executablePath()
	if err != nil {
		return meta.KeyRef{}, fmt.Errorf("locating condatainer binary: %w", err)
	}

	source, err := realPath(artifact)
	if err != nil {
		return meta.KeyRef{}, err
	}
	scratch, err := jobScratch()
	if err != nil {
		return meta.KeyRef{}, fmt.Errorf("stage identity mount: %w", err)
	}
	mnt, err := os.MkdirTemp(scratch, "cnt-ident-")
	if err != nil {
		return meta.KeyRef{}, fmt.Errorf("stage identity mount: %w", err)
	}
	defer os.RemoveAll(mnt)

	work := fmt.Sprintf("%s _payload_key %s '' %d", utils.ShellQuote(self), utils.ShellQuote(mnt), runtime.GOMAXPROCS(0))
	var stdout, stderr bytes.Buffer
	err = MountedRun(ctx, []Mount{{Bin: squashfuse, Args: []string{source}, Path: mnt}}, []string{source, self}, work,
		execpkg.IO{Stdout: &stdout, Stderr: &stderr})
	if err != nil {
		return meta.KeyRef{}, fmt.Errorf("read %s to identify it: %w: %s", artifact, err, stderr.String())
	}

	// The mount may print notices around the command's own output; the key is
	// the one line that is a digest.
	for _, line := range strings.Fields(stdout.String()) {
		if sha256Hex.MatchString(line) {
			return meta.KeyRef{Scheme: string(key.PayloadTreeV1), SHA256: line}, nil
		}
	}
	return meta.KeyRef{}, fmt.Errorf("read %s to identify it: the payload walk printed no key", artifact)
}

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ErrNoPayloadKey reports an artifact whose manifest records no payload key: a
// Conda or definition build, which its other keys already pin.
var ErrNoPayloadKey = errors.New("overlay records no payload key")

// ErrPayloadMismatch reports a payload that was read and is not the one its manifest records.
var ErrPayloadMismatch = errors.New("payload does not match")

// VerifyPayload reads the packed artifact's payload and checks it against the key
// its manifest records: the payload key, or for a frozen environment its
// identity.
//   - An artifact with neither is ErrNoPayloadKey once all its files could be read.
//   - A different payload is ErrPayloadMismatch, and one that cannot be read is tool.ErrCorrupt.
func VerifyPayload(ctx context.Context, artifact string) error {
	m, err := meta.ReadManifest(artifact)
	if err != nil {
		return err
	}
	want := m.Keys.Payload
	if m.BuildType == meta.BuildTypeSnapshot {
		want = m.Keys.Identity
	}
	if want.Empty() {
		if err := squashfs.ReadAll(ctx, artifact); err != nil {
			return err
		}
		return fmt.Errorf("%w: %s", ErrNoPayloadKey, artifact)
	}
	got, err := TreeIdentity(ctx, artifact)
	if err != nil {
		if damage := squashfs.ReadAll(ctx, artifact); errors.Is(damage, tool.ErrCorrupt) {
			return damage
		}
		return err
	}
	if got.SHA256 != want.SHA256 {
		return fmt.Errorf("%w: %s is %s, its manifest records %s", ErrPayloadMismatch, artifact, got.Digest(), want.Digest())
	}
	return nil
}
