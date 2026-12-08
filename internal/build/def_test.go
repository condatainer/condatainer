package build

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/utils"
)

func TestSynthesizeDefFromURI(t *testing.T) {
	tmpDir := t.TempDir()

	// Apptainer stores exactly these bytes at /.singularity.d/Singularity when
	// it builds the same URI, so an image imported from such a build derives the
	// same recipe digest. Hashing is over the comment-stripped def, which is why
	// the headers are absent here and the trailing blank line is not.
	t.Run("docker URI matches what Apptainer synthesizes", func(t *testing.T) {
		path, err := synthesizeDefFromURI("docker://ubuntu:22.04", tmpDir)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read def: %v", err)
		}
		const want = "bootstrap: docker\nfrom: ubuntu:22.04\n\n"
		if got := string(utils.StripComments(data)); got != want {
			t.Errorf("stripped def = %q, want %q", got, want)
		}
		if !strings.Contains(string(data), "docker://ubuntu:22.04") {
			t.Errorf("header should record the source URI, got:\n%s", data)
		}
	})

	t.Run("rejects non-URI source", func(t *testing.T) {
		if _, err := synthesizeDefFromURI("/path/to/local.def", tmpDir); err == nil {
			t.Error("expected error for non-URI source, got nil")
		}
	})
}

// The staged metadata reaches the image by being written into the sandbox, so
// what the pack sees at <sandbox>/.cnt is what ends up at /.cnt.
func TestCopyMetaIntoSandbox(t *testing.T) {
	dir := t.TempDir()
	metaDir := filepath.Join(dir, "staged")
	sandbox := filepath.Join(dir, "rootfs")
	if err := os.MkdirAll(metaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sandbox, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := meta.StageManifest(metaDir, meta.Manifest{
		SchemaVersion: meta.SchemaVersion,
		Name:          "ubuntu24/base",
		Type:          artifact.TypeOS,
		BuildType:     "def",
		Platform:      meta.NativePlatform(),
	}); err != nil {
		t.Fatalf("StageManifest: %v", err)
	}

	if err := copyMetaIntoSandbox(metaDir, sandbox); err != nil {
		t.Fatalf("copyMetaIntoSandbox: %v", err)
	}
	if _, err := os.Stat(filepath.Join(sandbox, meta.DirName, meta.FileName)); err != nil {
		t.Errorf("manifest did not land in the sandbox: %v", err)
	}
}

// A definition with nothing staged still builds.
func TestCopyMetaIntoSandboxWithoutMetadata(t *testing.T) {
	sandbox := t.TempDir()
	if err := copyMetaIntoSandbox("", sandbox); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(sandbox, meta.DirName)); err == nil {
		t.Error("created a .cnt directory for metadata that was never staged")
	}
}
func TestSynthesizedDefCarriesMetadata(t *testing.T) {
	tmpDir := t.TempDir()
	const uri = "docker://ubuntu:22.04"

	defPath, err := synthesizeDefFromURI(uri, tmpDir)
	if err != nil {
		t.Fatalf("synthesizeDefFromURI: %v", err)
	}
	data, err := os.ReadFile(defPath)
	if err != nil {
		t.Fatal(err)
	}

	rec, err := recipe.Parse("myubuntu.def", bytes.NewReader(data))
	if err != nil {
		t.Fatalf("synthesized def does not parse as a recipe: %v\n%s", err, data)
	}
	if !strings.Contains(rec.Description, uri) {
		t.Errorf("description = %q, want it to name %s", rec.Description, uri)
	}
	if rec.URL != uri {
		t.Errorf("url = %q, want %q", rec.URL, uri)
	}
	if rec.Type != artifact.TypeOS {
		t.Errorf("type = %q, want %q — a bare image is a root layer, not an app", rec.Type, artifact.TypeOS)
	}

	// The directives still have to be readable — Apptainer parses a def header
	// case-insensitively, and so does parseBootstrap, which resolves the digest.
	if boot := parseBootstrap(data); boot.Agent != "docker" || boot.From != "ubuntu:22.04" {
		t.Errorf("parseBootstrap = %+v, want {docker ubuntu:22.04}:\n%s", boot, data)
	}
}

func TestCheckBash(t *testing.T) {
	sandbox := t.TempDir()
	if err := checkBash(sandbox); err == nil {
		t.Error("no /bin/bash: want an error")
	}

	binDir := filepath.Join(sandbox, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	bashFile := filepath.Join(binDir, "bash")
	if err := os.WriteFile(bashFile, nil, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := checkBash(sandbox); err == nil {
		t.Error("/bin/bash not executable: want an error")
	}

	if err := os.Chmod(bashFile, 0o755); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	if err := checkBash(sandbox); err != nil {
		t.Errorf("executable /bin/bash: got %v, want nil", err)
	}
}

// Under --store a definition whose identity holds an upstream is skipped when that build is stored.
// Nothing listens at the registry, so the upstream is unrecorded and no network is used.
func TestStoreSkipsADefinitionAlreadyStored(t *testing.T) {
	if _, err := exec.LookPath("mksquashfs"); err != nil {
		t.Skip("mksquashfs not available")
	}
	root := t.TempDir()
	images := filepath.Join(root, "condatainer", "images")
	if err := os.MkdirAll(images, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SCRATCH", root)
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("CNT_EXTRA_ROOT", "")
	t.Setenv("CNT_ROOT", "")
	config.InitDataPaths()
	InvalidateInstalledOverlays()
	t.Cleanup(func() { config.InitDataPaths(); InvalidateInstalledOverlays() })

	for name, source := range map[string]string{
		"a file":   filepath.Join(t.TempDir(), "os.def"),
		"a scheme": "docker://127.0.0.1:1/base:1",
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			if !strings.Contains(source, "://") {
				def := "Bootstrap: docker\nFrom: 127.0.0.1:1/base:1\n"
				if err := os.WriteFile(source, []byte(def), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			plan := func() *BuildObject {
				obj, err := FromExternalSource(ctx, filepath.Join(images, "skiptest"), source, true, images, false)
				if err != nil {
					t.Fatal(err)
				}
				obj.SetStoreOverflow(true)
				return obj
			}
			storeDefinition(t, ctx, plan(), source)

			// A build that is not skipped goes on to Apptainer, which cannot reach the registry.
			if err := plan().buildDef(ctx); err != nil {
				t.Errorf("buildDef = %v, want the stored build to be skipped", err)
			}
		})
	}
}

// storeDefinition files an image in the store as a finished build of obj would, with no payload.
func storeDefinition(t *testing.T, ctx context.Context, obj *BuildObject, source string) {
	t.Helper()
	path := source
	if strings.Contains(source, "://") {
		var err error
		if path, err = synthesizeDefFromURI(source, t.TempDir()); err != nil {
			t.Fatal(err)
		}
	}
	def, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	obj.captureSynthesizedRecipe(path, def)
	obj.resolveUpstream(ctx, def)
	if err := obj.deriveKeys(ctx); err != nil {
		t.Fatal(err)
	}
	metaDir, err := stageMetadata(ctx, obj)
	if err != nil {
		t.Fatal(err)
	}
	out := obj.tgt.Path + ".prepared"
	cmd := exec.Command("mksquashfs", filepath.Dir(metaDir), out, "-no-progress", "-noappend", "-quiet", "-no-xattrs")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mksquashfs: %v\n%s", err, output)
	}
	if _, err := obj.publishToStore(out, obj.tgt.Path); err != nil {
		t.Fatal(err)
	}
	obj.Cleanup(false) //nolint:errcheck
}
