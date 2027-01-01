package build

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/libexec"
	"github.com/condatainer/condatainer/internal/utils"
)

// withProvisionedLibexec points CNT_LIBEXEC at a fresh temp directory and
// drops stub bin/apptainer and bin/micromamba there, satisfying libexec.Dir's
// marker check. Mirrors internal/toolpath's own test helper of the same name,
// duplicated here rather than imported: libexec's test helpers are unexported.
func withProvisionedLibexec(t *testing.T) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "libexec")
	t.Setenv("CNT_LIBEXEC", dir)

	bin := filepath.Join(dir, "bin")
	if err := utils.MkdirAllShared(bin); err != nil {
		t.Fatalf("failed to create stub bin dir: %v", err)
	}
	for _, name := range []string{"apptainer", "micromamba"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatalf("failed to write stub %s: %v", name, err)
		}
	}
}

// newPackObject builds the minimum BuildObject the packer reads: a workspace
// layout and a Spec complete enough to render both metadata documents.
func newPackObject(t *testing.T, typ artifact.Type) *BuildObject {
	t.Helper()
	tmpDir := t.TempDir()
	name := "samtools/1.21"
	b := &BuildObject{
		ws: workspaceFor(name, tmpDir, false),
		spec: Spec{
			Image:  ImageSpec{Name: name, Type: typ, Description: "SAMtools", Prefix: meta.Prefix(name, typ)},
			Source: SourceSpec{Conda: &CondaSource{Package: &CondaPackage{Name: "samtools", Version: "1.21"}}},
		},
	}
	return b
}

// Both documents are staged, since an image carrying only one of them is either
// unmountable or unexplainable.
func TestStageMetadataWritesBothDocuments(t *testing.T) {
	b := newPackObject(t, artifact.TypeApp)

	dir, err := stageMetadata(t.Context(), b)
	if err != nil {
		t.Fatalf("stageMetadata: %v", err)
	}
	if filepath.Base(dir) != meta.DirName {
		t.Errorf("staged into %q, want a directory named %q", dir, meta.DirName)
	}

	runtime, err := meta.MarshalRuntime(b.Runtime())
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, meta.RuntimeFileName))
	if err != nil {
		t.Fatalf("reading staged %s: %v", meta.RuntimeFileName, err)
	}
	if string(data) != string(runtime) {
		t.Errorf("staged %s = %s, want %s", meta.RuntimeFileName, data, runtime)
	}

	// The manifest is not compared byte for byte: staging stamps build.created,
	// which Manifest() deliberately does not carry. Check the stamp, then clear
	// it and hold the rest to the projection.
	data, err = os.ReadFile(filepath.Join(dir, meta.FileName))
	if err != nil {
		t.Fatalf("reading staged %s: %v", meta.FileName, err)
	}
	var staged meta.Manifest
	if err := json.Unmarshal(data, &staged); err != nil {
		t.Fatalf("staged manifest is not JSON: %v", err)
	}
	if staged.Build.Created.IsZero() {
		t.Error("staging did not stamp build.created")
	} else if since := time.Since(staged.Build.Created); since < 0 || since > time.Minute {
		t.Errorf("build.created = %s, %s away from now", staged.Build.Created, since)
	}
	staged.Build.Created = time.Time{}

	want, err := meta.MarshalManifest(b.Manifest())
	if err != nil {
		t.Fatal(err)
	}
	got, err := meta.MarshalManifest(staged)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("staged %s = %s, want %s", meta.FileName, got, want)
	}
}

// SOURCE_DATE_EPOCH sets build.created, so builds on several machines share a
// date tag; a malformed value stops the build.
func TestStageMetadataTakesSourceDateEpoch(t *testing.T) {
	t.Setenv(EnvSourceDateEpoch, "1759276800")
	b := newPackObject(t, artifact.TypeApp)
	dir, err := stageMetadata(t.Context(), b)
	if err != nil {
		t.Fatalf("stageMetadata: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, meta.FileName))
	if err != nil {
		t.Fatal(err)
	}
	var m meta.Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	if want := time.Unix(1759276800, 0).UTC(); !m.Build.Created.Equal(want) {
		t.Errorf("build.created = %s, want %s", m.Build.Created, want)
	}

	t.Setenv(EnvSourceDateEpoch, "yesterday")
	if _, err := stageMetadata(t.Context(), newPackObject(t, artifact.TypeApp)); err == nil {
		t.Error("a malformed SOURCE_DATE_EPOCH was accepted")
	}
}

// Metadata that would not survive a read back must stop the build while there is
// still no image, not after one is installed and read back as broken.
func TestStageMetadataRejectsInvalidMetadata(t *testing.T) {
	b := newPackObject(t, artifact.TypeApp)
	b.spec.Image.Prefix = "" // an app with no prefix cannot be resolved at load time

	if _, err := stageMetadata(t.Context(), b); err == nil {
		t.Fatal("staged metadata that does not validate")
	}
	if _, err := os.Stat(b.ws.MetaDir); err == nil {
		t.Error("invalid metadata left a staged directory behind")
	}
}

// The staged directory has to reach mksquashfs still called .cnt, because
// mksquashfs names an archive root after its source's basename.
func TestSquashfsSourcesCarryMetaDirName(t *testing.T) {
	b := newPackObject(t, artifact.TypeApp)
	metaDir := b.ws.MetaDir

	sources, keepAsDirectory := packSources(b, "/host/build/cnt", metaDir)

	if len(sources) != 2 || sources[0] != "/host/build/cnt" || sources[1] != metaDir {
		t.Errorf("sources = %v, want [%q %q]", sources, "/host/build/cnt", metaDir)
	}
	if !keepAsDirectory {
		t.Error("keepAsDirectory = false, want true")
	}
	if filepath.Base(metaDir) != meta.DirName {
		t.Errorf("metadata source %q does not end in %q", metaDir, meta.DirName)
	}
}

// An empty metaDir packs the payload alone, which is what keeps the packer
// usable for anything that has no metadata to add.
func TestSquashfsWithoutMetaDirPacksPayloadOnly(t *testing.T) {
	b := newPackObject(t, artifact.TypeApp)

	sources, keepAsDirectory := packSources(b, b.ws.CntDir, "")

	if len(sources) != 1 || sources[0] != b.ws.CntDir {
		t.Errorf("sources = %v, want [%q]", sources, b.ws.CntDir)
	}
	if !keepAsDirectory {
		t.Error("keepAsDirectory = false, want true")
	}
}

// The two-source layout is only correct if mksquashfs actually puts both
// documents under /.cnt. Generating the command and asserting on its text cannot
// show that, so this runs the real thing and reads them back.
func TestPackedImageMetadataIsReadable(t *testing.T) {
	if _, err := exec.LookPath("mksquashfs"); err != nil {
		t.Skip("mksquashfs not available")
	}

	b := newPackObject(t, artifact.TypeApp)
	payload := filepath.Join(b.ws.CntDir, b.spec.Image.Name, "bin")
	if err := os.MkdirAll(payload, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(payload, "samtools"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	metaDir, err := stageMetadata(t.Context(), b)
	if err != nil {
		t.Fatalf("stageMetadata: %v", err)
	}

	out := filepath.Join(t.TempDir(), "samtools--1.21.sqf")
	if err := os.Chmod(filepath.Dir(out), 0o755); err != nil {
		t.Fatal(err)
	}
	old := syscall.Umask(0o002)
	err = createSquashfs(t.Context(), b, false, b.ws.CntDir, metaDir, out)
	syscall.Umask(old)
	if err != nil {
		t.Fatalf("createSquashfs: %v", err)
	}
	if info, err := os.Stat(out); err != nil || info.Mode().Perm() != 0o664 {
		t.Errorf("packed image = %v, %v; want the permissions the umask gives, 0664", info, err)
	}

	manifest, err := meta.ReadManifest(out)
	if err != nil {
		t.Fatalf("meta.ReadManifest on the packed image: %v", err)
	}
	if manifest.Name != b.spec.Image.Name || manifest.Type != artifact.TypeApp {
		t.Errorf("manifest = %+v, want name %q type %q", manifest, b.spec.Image.Name, artifact.TypeApp)
	}
	if manifest.BuildType != BuildTypeConda {
		t.Errorf("build_type = %q, want %q", manifest.BuildType, BuildTypeConda)
	}

	rt, err := meta.ReadRuntime(out)
	if err != nil {
		t.Fatalf("meta.ReadRuntime on the packed image: %v", err)
	}
	if rt.Prefix != meta.Prefix(b.spec.Image.Name, artifact.TypeApp) {
		t.Errorf("prefix = %q", rt.Prefix)
	}

	// The payload has to survive beside the metadata, not be replaced by it.
	list, err := exec.CommandContext(t.Context(), "unsquashfs", "-l", out).Output()
	if err != nil {
		t.Fatalf("unsquashfs -l: %v", err)
	}
	for _, want := range []string{
		"squashfs-root/cnt/samtools/1.21/bin/samtools",
		"squashfs-root" + meta.Path,
		"squashfs-root" + meta.RuntimePath,
	} {
		if !strings.Contains(string(list), want) {
			t.Errorf("packed image is missing %s:\n%s", want, list)
		}
	}
}

// The build's own scratch directory sits beside the payload and the metadata, so
// the packer must not sweep it into the image.
func TestPackedImageExcludesBuildScratch(t *testing.T) {
	if _, err := exec.LookPath("mksquashfs"); err != nil {
		t.Skip("mksquashfs not available")
	}

	b := newPackObject(t, artifact.TypeApp)
	b.buildType = BuildTypeScript
	if err := os.MkdirAll(filepath.Join(b.ws.CntDir, b.spec.Image.Name), 0o755); err != nil {
		t.Fatal(err)
	}
	scratch := b.ws.TmpDir
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scratch, "huge.pkg"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	metaDir, err := stageMetadata(t.Context(), b)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out.sqf")
	if err := createSquashfs(t.Context(), b, false, b.ws.CntDir, metaDir, out); err != nil {
		t.Fatalf("createSquashfs: %v", err)
	}
	if b.keys.Payload.Empty() {
		t.Error("the payload was packed without a payload key")
	}

	list, err := exec.CommandContext(t.Context(), "unsquashfs", "-l", out).Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(list), "huge.pkg") {
		t.Errorf("build scratch leaked into the image:\n%s", list)
	}
}

func TestSquashfsProgressFollowsQuietMode(t *testing.T) {
	script := squashfsScript("mksquashfs", []string{"/cnt"}, "/images/out.sqf", 2, 0, "128k", "-comp zstd", true)
	if !strings.Contains(script, " -quiet ") {
		t.Fatalf("mksquashfs command does not suppress final statistics:\n%s", script)
	}
	if strings.Contains(script, "-no-progress") {
		t.Fatalf("mksquashfs command suppresses progress:\n%s", script)
	}

	prev := utils.QuietMode
	utils.QuietMode = true
	t.Cleanup(func() { utils.QuietMode = prev })
	quiet := squashfsScript("mksquashfs", []string{"/cnt"}, "/images/out.sqf", 2, 0, "128k", "-comp zstd", true)
	if !strings.Contains(quiet, " -no-progress ") {
		t.Fatalf("quiet mode still shows progress:\n%s", quiet)
	}
}

// mksquashfs's cache is a quarter of the build's memory, at least 512 MB, and is left alone when the memory is unknown.
func TestPackCacheFollowsBuildMemory(t *testing.T) {
	for jobMB, want := range map[int64]int{0: 0, 1024: 512, 8192: 2048, 12288: 3072, 1 << 20: 262144} {
		if got := packCacheMB(jobMB); got != want {
			t.Errorf("packCacheMB(%d) = %d, want %d", jobMB, got, want)
		}
	}
	if s := squashfsScript("mksquashfs", []string{"/cnt"}, "/o.sqf", 2, 2048, "128k", "-comp zstd", true); !strings.Contains(s, " -mem 2048M -b 128k ") {
		t.Errorf("cache size missing from the pack command:\n%s", s)
	}
	if s := squashfsScript("mksquashfs", []string{"/cnt"}, "/o.sqf", 2, 0, "128k", "-comp zstd", true); strings.Contains(s, "-mem") {
		t.Errorf("unknown memory still caps the cache:\n%s", s)
	}
}

// Flushing a file that does not exist yet is not an error, and stopping waits for the flusher to end.
func TestFlushWhilePackingStops(t *testing.T) {
	stop := flushWhilePacking(filepath.Join(t.TempDir(), "missing.sqf"))
	time.Sleep(flushInterval + 200*time.Millisecond)
	stop()
}

// The conda install phase must not know where the image lands: that is what lets
// a cancelled install leave nothing next to the installed images.
func TestCondaInstallDoesNotPackOrTouchTarget(t *testing.T) {
	withProvisionedLibexec(t)
	b := newPackObject(t, artifact.TypeApp)
	b.buildType = BuildTypeConda
	b.packageName, b.packageVersion = "samtools", "1.21"
	b.tgt = targetFor(filepath.Join(t.TempDir(), "images", "samtools--1.21.sqf"))

	opts, err := b.condaInstallExecOpts()
	if err != nil {
		t.Fatalf("condaInstallExecOpts: %v", err)
	}

	script := strings.Join(opts.Command, " ")
	if strings.Contains(script, "mksquashfs") {
		t.Errorf("install phase still packs:\n%s", script)
	}
	if !strings.Contains(script, "micromamba create") {
		t.Errorf("install phase does not install:\n%s", script)
	}
	if strings.Contains(strings.Join(opts.BindPaths, " "), filepath.Dir(b.tgt.Path)) {
		t.Errorf("install phase binds the images dir: %v", opts.BindPaths)
	}
}

// Each spec, the env file and the pack's paths reach their program whole,
// whatever a shell would make of them.
func TestShellCommandsKeepEachValueOneWord(t *testing.T) {
	withProvisionedLibexec(t)
	mm, ok := libexec.MicromambaPath()
	if !ok {
		t.Fatal("no stub micromamba")
	}
	echoArgs := []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n")
	if err := os.WriteFile(mm, echoArgs, 0o755); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Chdir(dir)
	run := func(script string) []string {
		out, err := exec.Command("bash", "-c", script).Output()
		if err != nil {
			t.Fatalf("%s: %v", script, err)
		}
		return strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	}

	envFile := filepath.Join(dir, "my envs", "it's.yml")
	list, err := NewCondaObjectWithPackages("x", []string{"python>=3.10,<3.12", "samtools/1.21", "numpy[build=*]"}, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	file, err := NewCondaObjectWithSource("x", envFile, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		b    *BuildObject
		want []string
	}{
		{list, []string{"/cnt/x", "python>=3.10,<3.12", "samtools=1.21", "numpy[build=*]"}},
		{file, []string{"/cnt/x", "-f", envFile}},
	} {
		cmd, _, err := tc.b.buildCreateCmd("/cnt/x", t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		// The command names micromamba where a build container sees it. The stub stands in for it.
		args := run(strings.Replace(cmd, MicromambaBin, mm, 1))
		if got := args[slices.Index(args, "-p")+1:]; !slices.Equal(got, tc.want) {
			t.Errorf("arguments after -p = %q, want %q", got, tc.want)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("a spec wrote into the directory: %v %v", entries, err)
	}

	source, target := filepath.Join(dir, "my payload"), filepath.Join(dir, "my images", "x.sqf")
	args := run(squashfsScript(mm, []string{source}, target, 1, 0, "128k", "-comp zstd", false))
	if !slices.Contains(args, source) || !slices.Contains(args, target) {
		t.Errorf("pack arguments = %q, want %q and %q whole", args, source, target)
	}
}
