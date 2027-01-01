package freeze

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A path with a space or a comma cannot be written into a --fusemount specification, so it is reached through a link in the job's directory.
func TestBuildJobLinksAPathItCannotPass(t *testing.T) {
	dir, src := t.TempDir(), filepath.Join(t.TempDir(), "a dir", "x,y.sqf")
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	mnt := t.TempDir()

	spec, err := buildJob(dir, []Mount{{Bin: "/opt/squashfuse_ll", Args: []string{"-o", "ro", src}, Path: mnt}}, nil, "true\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(spec.Mounts) != 1 || strings.ContainsAny(strings.TrimPrefix(spec.Mounts[0], "container:"), ",") ||
		strings.Count(spec.Mounts[0], " ") != 4 {
		t.Fatalf("mount = %q, want a specification with no space or comma inside a word", spec.Mounts)
	}
	link := strings.Fields(spec.Mounts[0])[3]
	if got, err := os.Readlink(link); err != nil || got != src {
		t.Errorf("link %s points at %q (%v), want %s", link, got, err, src)
	}
	if !slices.Contains(spec.Binds, filepath.Dir(src)) {
		t.Errorf("binds = %v, want the directory of %s", spec.Binds, src)
	}

	if _, err := buildJob(t.TempDir(), []Mount{{Bin: "/opt/f", Args: []string{"-o", "a,b"}, Path: mnt}}, nil, ""); err == nil {
		t.Error("an option with a comma that is not a path was accepted")
	}
}

// A path that does not exist yet stands for its parent, and a path under one already bound is not bound again.
func TestJobBindsStandInForTheParentAndDropWhatIsCovered(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	binds, err := jobBinds([]string{filepath.Join(dir, "out", "new.sqf"), sub, dir})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(binds, dir) {
		t.Fatalf("binds = %v, want %s", binds, dir)
	}
	for _, b := range binds {
		if b == sub || strings.HasPrefix(b, dir+"/") {
			t.Errorf("binds = %v: %s is under %s, which is bound", binds, b, dir)
		}
	}
}

// A directory with a comma in its name cannot be bound, and the refusal says so.
func TestJobBindsRefuseAPathABindCannotCarry(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a,b")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := jobBinds([]string{dir}); err == nil || !strings.Contains(err.Error(), "comma") {
		t.Errorf("err = %v, want a refusal that names the comma", err)
	}
}

// The job binds /etc/passwd and /etc/group as files, never /etc: the host's resolv.conf can be a link into /run, which the job's root lacks.
func TestJobBindsLeaveTheHostEtcOut(t *testing.T) {
	binds, err := jobBinds(nil)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(binds, "/etc") {
		t.Errorf("binds = %v, want /etc left out", binds)
	}
	for _, f := range systemFiles {
		if _, err := os.Stat(f); err == nil && !slices.Contains(binds, f) {
			t.Errorf("binds = %v, want %s bound as a file", binds, f)
		}
	}
}

// The job sees a link but not the folder it leads to, so every path is resolved first.
func TestLinkedPathsReachTheJob(t *testing.T) {
	requireSquashfs(t)
	requireJob(t)
	link := func(target string) string {
		path := filepath.Join(artifactDir(t), filepath.Base(target))
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		return path
	}
	img := newImage(t, "cd upper\nmkdir cnt_env")
	writeInto(t, img, "/upper/cnt_env", "tool", "payload\n")

	scratch := link(t.TempDir())
	t.Setenv("CNT_TMPDIR", scratch)
	sqf := freezeImage(t, link(img)).Path
	if _, err := TreeIdentity(context.Background(), link(sqf)); err != nil {
		t.Errorf("identity of a linked archive: %v", err)
	}
	// The link to the scratch folder is beside the new image, which the job sees.
	res := unfreezeInto(t, link(sqf), UnfreezeOptions{Sparse: true, Target: filepath.Join(filepath.Dir(scratch), "env.img")})
	if _, found := imgEntry(t, res.Path, "/upper/cnt_env", "tool"); !found {
		t.Error("the payload did not come back")
	}
}

func TestUnfreezeRefusesAnEmptyMount(t *testing.T) {
	requireSquashfs(t)
	requireJob(t)
	stage, out := artifactDir(t), artifactDir(t)
	for _, dir := range []string{"upper", "work", "empty"} {
		if err := os.Mkdir(filepath.Join(stage, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sqf, target := filepath.Join(out, "empty.sqf"), filepath.Join(out, "env.img")
	if said, err := exec.Command(hostTool(t, "mksquashfs"), filepath.Join(stage, "empty"), sqf, "-no-progress").CombinedOutput(); err != nil {
		t.Fatalf("mksquashfs: %v\n%s", err, said)
	}
	opts := UnfreezeOptions{Sparse: true, UID: os.Getuid(), GID: os.Getgid()}
	if err := buildImage(context.Background(), opts, sqf, target, stage, 16, 0); err == nil {
		t.Error("an empty mount made an image")
	}
	if _, err := os.Stat(target); err == nil {
		t.Error("the image stayed")
	}
}
