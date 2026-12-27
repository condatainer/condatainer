package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact/compare"
	"github.com/condatainer/condatainer/internal/image"
)

// fixture builds a reader over a map of content → artifact, so promotion can be
// tested without real SquashFS. Keyed by content rather than path because
// promotion renames: an artifact is the same artifact wherever it lands.
type fixture struct {
	t         *testing.T
	artifacts map[string]compare.Artifact
}

func newFixture(t *testing.T) *fixture {
	return &fixture{t: t, artifacts: map[string]compare.Artifact{}}
}

func (f *fixture) write(path, name, identity string) string {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o775); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(identity), 0o664); err != nil {
		f.t.Fatal(err)
	}
	f.artifacts[identity] = transactionArtifact(name, identity)
	return path
}

// flat writes a bare-name artifact in root.
func (f *fixture) flat(root, name, identity string) string {
	return f.write(filepath.Join(root, image.EncodeArtifactName(name)+".sqf"), name, identity)
}

// stored writes an identity-addressed artifact in root's store/.
func (f *fixture) stored(root, name, identity string) string {
	filename, err := Filename(name, keyRef("identity-v1", "sha256:"+identity), DefaultPrefixChars)
	if err != nil {
		f.t.Fatal(err)
	}
	return f.write(filepath.Join(root, DirName, filename), name, identity)
}

func (f *fixture) read(path string) (compare.Artifact, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return compare.Artifact{}, err
	}
	if artifact, ok := f.artifacts[string(data)]; ok {
		return artifact, nil
	}
	return compare.Artifact{}, errors.New("not an artifact")
}

func query(identity string) IdentityQuery {
	return IdentityQuery{Scheme: "identity-v1", SHA256: identity}
}

var (
	idA = strings.Repeat("a", 64)
	idB = strings.Repeat("b", 64)
)

// The ordinary swap: the store entry takes the bare name and the incumbent goes
// to the same root's store/, where it is still resolvable by identity.
func TestPromoteSwapsInsideOneRoot(t *testing.T) {
	root := t.TempDir()
	f := newFixture(t)
	flat := f.flat(root, "star/2.7", idA)
	entry := f.stored(root, "star/2.7", idB)

	result, err := promote("star/2.7", query(idB), []string{root}, []string{root}, f.read)
	if err != nil {
		t.Fatal(err)
	}
	if result.Promoted.Path != flat {
		t.Errorf("promoted to %q, want %q", result.Promoted.Path, flat)
	}
	if len(result.Demoted) != 1 || filepath.Dir(result.Demoted[0].Path) != filepath.Join(root, DirName) {
		t.Fatalf("demoted = %+v, want one path in the root's store/", result.Demoted)
	}
	if _, err := os.Stat(entry); !os.IsNotExist(err) {
		t.Errorf("the promoted entry is still in the store: %v", err)
	}
	// Both identities still resolve, which is what keeps other people's locks working.
	for _, id := range []string{idA, idB} {
		if _, _, err := resolveWith(t, f, root, id); err != nil {
			t.Errorf("identity %s… no longer resolves: %v", id[:6], err)
		}
	}
}

func resolveWith(t *testing.T, f *fixture, root, identity string) (Candidate, Report, error) {
	t.Helper()
	report := scan(ScanOptions{Dirs: []string{root}, Name: "star/2.7"}, f.read, nil)
	candidate, err := ResolveIdentityIn("star/2.7", query(identity), report)
	return candidate, report, err
}

// A root with no flat copy needs no demotion: one rename, and the farther copy
// is left in place and reported as shadowed.
func TestPromoteInNearerRootShadowsRatherThanMoves(t *testing.T) {
	near, far := t.TempDir(), t.TempDir()
	f := newFixture(t)
	farFlat := f.flat(far, "star/2.7", idA)
	f.stored(near, "star/2.7", idB)

	result, err := promote("star/2.7", query(idB), []string{near}, []string{near, far}, f.read)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Demoted) != 0 {
		t.Errorf("demoted %+v, but the nearer root held no flat copy", result.Demoted)
	}
	if result.Shadows != farFlat {
		t.Errorf("shadows = %q, want %q", result.Shadows, farFlat)
	}
	if _, err := os.Stat(farFlat); err != nil {
		t.Errorf("the shadowed copy was disturbed: %v", err)
	}
	if want := filepath.Join(near, "star--2.7.sqf"); result.Promoted.Path != want {
		t.Errorf("promoted to %q, want %q", result.Promoted.Path, want)
	}
}

// A farther layer's default changes while a nearer root still holds the name. The nearer
// build is reported and left alone, and a copy of the build elsewhere is not touched.
func TestPromoteInAFartherLayerReportsTheNearerBuild(t *testing.T) {
	near, far := t.TempDir(), t.TempDir()
	f := newFixture(t)
	nearFlat, nearEntry := f.flat(near, "star/2.7", idA), f.stored(near, "star/2.7", idB)
	farFlat := f.flat(far, "star/2.7", idA)
	f.stored(far, "star/2.7", idB)

	for _, already := range []bool{false, true} {
		result, err := promote("star/2.7", query(idB), []string{far}, []string{near, far}, f.read)
		if err != nil {
			t.Fatal(err)
		}
		if result.Promoted.Path != farFlat || result.AlreadyFlat != already || result.ShadowedBy.Path != nearFlat || result.Shadows != "" {
			t.Errorf("result = %+v, want %s promoted under %s", result, farFlat, nearFlat)
		}
	}
	for _, path := range []string{nearFlat, nearEntry} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("a build of the nearer layer moved: %v", err)
		}
	}
	if result, err := promote("star/2.7", query(idA), []string{far}, []string{near, far}, f.read); err != nil || result.ShadowedBy.Path != "" {
		t.Errorf("result = %+v, %v; the name gives the promoted build, so nothing shadows it", result, err)
	}
}

// Two directories of one layer have one default, so the nearer one gives the name up.
func TestPromoteTreatsTheDirectoriesOfALayerAsOne(t *testing.T) {
	idC := strings.Repeat("c", 64)
	for _, stored := range []bool{false, true} {
		scratch, home := t.TempDir(), t.TempDir()
		layer := []string{scratch, home}
		f := newFixture(t)
		inScratch := f.flat(scratch, "star/2.7", idA)
		want := 1
		if stored {
			f.flat(home, "star/2.7", idC)
			f.stored(home, "star/2.7", idB)
			want = 2
		} else {
			f.flat(home, "star/2.7", idB)
		}

		if err := os.Chmod(inScratch, 0o444); err != nil {
			t.Fatal(err)
		}
		if _, err := promote("star/2.7", query(idB), layer, layer, f.read); !errors.Is(err, image.ErrProtected) {
			t.Fatalf("err = %v, want ErrProtected", err)
		}
		if err := os.Chmod(inScratch, 0o664); err != nil {
			t.Fatal(err)
		}

		result, err := promote("star/2.7", query(idB), layer, layer, f.read)
		if err != nil {
			t.Fatal(err)
		}
		if result.AlreadyFlat || result.ShadowedBy.Path != "" || len(result.Demoted) != want {
			t.Errorf("result = %+v, want %d demoted", result, want)
		}
		if _, err := os.Stat(inScratch); !os.IsNotExist(err) {
			t.Errorf("the nearer directory still holds the name: %v", err)
		}
		if data, _ := os.ReadFile(filepath.Join(home, "star--2.7.sqf")); string(data) != idB {
			t.Error("the name does not give the promoted build")
		}
	}
}

// A build that only another layer has is not found.
func TestPromoteLooksOnlyInTheLayer(t *testing.T) {
	near, far := t.TempDir(), t.TempDir()
	f := newFixture(t)
	f.stored(far, "star/2.7", idB)
	if _, err := promote("star/2.7", query(idB), []string{near}, []string{near, far}, f.read); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

// The requested identity already answers to the name: report it, do not rename.
func TestPromoteIsANoOpWhenAlreadyFlat(t *testing.T) {
	root := t.TempDir()
	f := newFixture(t)
	flat := f.flat(root, "star/2.7", idA)

	result, err := promote("star/2.7", query(idA), []string{root}, []string{root}, f.read)
	if err != nil {
		t.Fatal(err)
	}
	if !result.AlreadyFlat || result.Promoted.Path != flat {
		t.Errorf("result = %#v, want a no-op on %q", result, flat)
	}
	if _, err := os.Stat(filepath.Join(root, DirName)); !os.IsNotExist(err) {
		t.Errorf("a no-op created a store directory: %v", err)
	}
}

// A cleared write bit is how an artifact is pinned, and it protects the
// incumbent from being demoted out from under whoever pinned it.
func TestPromoteRefusesAProtectedIncumbent(t *testing.T) {
	root := t.TempDir()
	f := newFixture(t)
	flat := f.flat(root, "star/2.7", idA)
	entry := f.stored(root, "star/2.7", idB)
	if err := os.Chmod(flat, 0o444); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(flat, 0o664) //nolint:errcheck

	_, err := promote("star/2.7", query(idB), []string{root}, []string{root}, f.read)
	if !errors.Is(err, image.ErrProtected) {
		t.Fatalf("error = %v, want ErrProtected", err)
	}
	if _, err := os.Stat(entry); err != nil {
		t.Errorf("a refused promotion moved the entry: %v", err)
	}
	if _, err := os.Stat(flat); err != nil {
		t.Errorf("a refused promotion moved the incumbent: %v", err)
	}
}

// A file that holds the name and is not a build has no address in the store, so the promotion is refused
// with what is wrong with it, before anything moves.
func TestPromoteRefusesANameHeldByNoBuild(t *testing.T) {
	broken := func(path string) error { return os.WriteFile(path, []byte("junk"), 0o664) }
	link := func(path string) error { return os.Symlink("/elsewhere.sqf", path) }
	for name, tc := range map[string]struct {
		hold func(string) error
		near bool // the file is in a nearer directory of the layer
		says string
	}{
		"broken":         {broken, false, "cannot be verified: not an artifact"},
		"link":           {link, false, "is a symbolic link"},
		"broken, nearer": {broken, true, "cannot be verified: not an artifact"},
	} {
		near, far := t.TempDir(), t.TempDir()
		f := newFixture(t)
		entry := f.stored(far, "star/2.7", idB)
		root := far
		if tc.near {
			root = near
		}
		held := filepath.Join(root, "star--2.7.sqf")
		if err := tc.hold(held); err != nil {
			t.Fatal(err)
		}
		dirs := []string{near, far}
		_, err := promote("star/2.7", query(idB), dirs, dirs, f.read)
		if !errors.Is(err, ErrNameHeld) || !strings.Contains(err.Error(), held+" "+tc.says) {
			t.Errorf("%s: err = %v", name, err)
		}
		for _, path := range []string{entry, held} {
			if _, err := os.Lstat(path); err != nil {
				t.Errorf("%s: a refused promotion moved a file: %v", name, err)
			}
		}
	}
}

// The interrupted state — both artifacts in store/, the bare name free — is
// what a crash between the two renames leaves, and re-running repairs it.
func TestPromoteRepairsAnInterruptedSwap(t *testing.T) {
	root := t.TempDir()
	f := newFixture(t)
	f.stored(root, "star/2.7", idA)
	f.stored(root, "star/2.7", idB)

	result, err := promote("star/2.7", query(idB), []string{root}, []string{root}, f.read)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, "star--2.7.sqf"); result.Promoted.Path != want {
		t.Errorf("promoted to %q, want %q", result.Promoted.Path, want)
	}
	if len(result.Demoted) != 0 {
		t.Errorf("demoted %+v, but nothing held the bare name", result.Demoted)
	}
}

// A demoted incumbent whose 12-character prefix is taken gets a longer one
// rather than colliding.
func TestDemoteLengthensACollidingPrefix(t *testing.T) {
	root := t.TempDir()
	f := newFixture(t)
	flat := f.flat(root, "star/2.7", idA)
	f.stored(root, "star/2.7", idB)

	// Squat the incumbent's natural store filename with something else.
	occupied, err := Filename("star/2.7", keyRef("identity-v1", "sha256:"+idA), DefaultPrefixChars)
	if err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(root, DirName, occupied), "star/2.7", strings.Repeat("c", 64))

	result, err := promote("star/2.7", query(idB), []string{root}, []string{root}, f.read)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Demoted) != 1 {
		t.Fatal("nothing was demoted")
	}
	if filepath.Base(result.Demoted[0].Path) == occupied {
		t.Fatalf("demotion overwrote the occupied filename %q", occupied)
	}
	if _, err := os.Stat(flat); err == nil {
		if data, _ := os.ReadFile(flat); string(data) == idA {
			t.Error("the incumbent still holds the bare name")
		}
	}
}

// A container reading the incumbent does not stop the swap, and its lock is
// still seen where the file went.
func TestPromoteMovesAnIncumbentInUse(t *testing.T) {
	root := t.TempDir()
	f := newFixture(t)
	flat := f.flat(root, "star/2.7", idA)
	f.stored(root, "star/2.7", idB)
	reader, err := image.AcquireLock(flat, false)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close() //nolint:errcheck

	result, err := promote("star/2.7", query(idB), []string{root}, []string{root}, f.read)
	if err != nil {
		t.Fatal(err)
	}
	if err := image.CheckAvailable(result.Demoted[0].Path, true); !errors.Is(err, image.ErrInUse) {
		t.Errorf("moved build: err = %v, want ErrInUse", err)
	}
	if err := image.CheckAvailable(flat, true); err != nil {
		t.Errorf("promoted build: %v", err)
	}
}
