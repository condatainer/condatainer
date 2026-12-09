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

// The variables of a snapshot and the .env over it merge as a mount merges them.
func TestStackEnv(t *testing.T) {
	got := stackEnv(
		[]meta.EnvVar{{Key: "PATH", Value: "/old"}, {Key: "REF", Value: "/a", Note: "reference"}, {Key: "KEEP", Value: "1"}},
		[]meta.EnvVar{{Key: "REF", Value: "/b"}},
	)
	want := []meta.EnvVar{{Key: "KEEP", Value: "1"}, {Key: "REF", Value: "/b", Note: "reference"}}
	if !slices.Equal(got, want) {
		t.Errorf("env = %+v, want %+v", got, want)
	}
}
