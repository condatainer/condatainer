package freeze

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/runtime/container"
)

// A .env that freeze could not carry whole is refused before the overlay is read,
// and nothing is written.
func TestFreezeRefusesAnEnvItCannotCarry(t *testing.T) {
	for _, tc := range []struct {
		name, text, at string
		want           error
	}{
		{"sets PATH", "REF=/data\nPATH={prefix}/tools:$PATH  ## extra tools\n", ".env", ErrSidecarPath},
		{"line without =", "# why\n\nREF=/data\nBAD /oops\n", ".env:4", container.ErrEnvLine},
		{"line without a name", "=/oops\n", ".env:1", container.ErrEnvLine},
		{"name with a blank", "MY VAR=x\n", ".env:1", container.ErrEnvLine},
		{"unset with two names", "unset A B\n", ".env:1", container.ErrEnvLine},
		{"unset of a name that is also set", "A=1\nunset A\n", ".env:2", container.ErrEnvLine},
		{"quote that never closes", "A=\"x\nB=y\n", ".env:1", container.ErrEnvLine},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			img, target := filepath.Join(dir, "env.img"), filepath.Join(dir, "env.sqf")
			for path, text := range map[string]string{img: "", img + ".env": tc.text} {
				if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			_, err := Freeze(context.Background(), Options{Image: img, Target: target})
			if !errors.Is(err, tc.want) || !strings.Contains(err.Error(), img+tc.at) {
				t.Fatalf("err = %v, want %v at %s", err, tc.want, tc.at)
			}
			if _, err := os.Stat(target); !os.IsNotExist(err) {
				t.Errorf("target exists after a refused freeze: %v", err)
			}
		})
	}
}

// The variables of a snapshot and the .env over it merge as a mount merges them, less the ones the .env unsets.
func TestStackEnv(t *testing.T) {
	got := stackEnv(
		[]meta.EnvVar{{Key: "PATH", Value: "/old"}, {Key: "REF", Value: "/a", Note: "reference"}, {Key: "KEEP", Value: "1"}, {Key: "GONE", Value: "2"}},
		[]meta.EnvVar{{Key: "REF", Value: "/b"}},
		[]string{"GONE", "NEVER_SET"},
	)
	want := []meta.EnvVar{{Key: "KEEP", Value: "1"}, {Key: "REF", Value: "/b", Note: "reference"}}
	if !slices.Equal(got, want) {
		t.Errorf("env = %+v, want %+v", got, want)
	}
}

// The .env that unfreeze writes reads back as the artifact's description and variables, whatever the values hold.
func TestUnfrozenSidecarReadsBackTheSame(t *testing.T) {
	env := []meta.EnvVar{
		{Key: "PLAIN", Value: "{prefix}/data", Note: "reference"},
		{Key: "HASHES", Value: "say ## hi"},
		{Key: "PADDED", Value: " x "},
		{Key: "QUOTED", Value: `"x" and 'y'`, Note: "both quotes"},
		{Key: "EMPTY", Value: ""},
	}
	img := filepath.Join(t.TempDir(), "env.img")
	if err := writeSidecar(img, meta.Manifest{Name: "env", Description: "R packages\nfor airway"}, env); err != nil {
		t.Fatal(err)
	}
	got, err := container.ReadEnvSidecarStrict(img)
	if err != nil || !slices.Equal(got.Vars, env) {
		t.Errorf("read back %+v, err %v, want %+v", got.Vars, err, env)
	}
	if want := "R packages for airway"; got.Description != want {
		t.Errorf("description = %q, want %q", got.Description, want)
	}
}
