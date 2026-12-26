package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/settings/settingstest"
)

func TestEnsureDefaultDistroRecordsOnce(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "source.json"),
		[]byte(`{"schema_version":1,"default_distro":"ubuntu24"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "recipes"), 0o755); err != nil {
		t.Fatal(err)
	}

	withAllTiers(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	settingstest.Override(t, "default_distro", "")
	Global.Sources = []catalog.Spec{{Name: "cnt", Base: root}}
	ResetCatalog()
	t.Cleanup(func() { recommendedDistro = ""; Global.Sources = nil; ResetCatalog() })

	cat, err := OpenCatalog(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	got, err := EnsureDefaultDistro(cat)
	if err != nil || got.Name != "ubuntu24" || got.Layer != "user" {
		t.Fatalf("EnsureDefaultDistro = %+v, %v, want ubuntu24 saved in user", got, err)
	}
	if DefaultDistro() != "ubuntu24" {
		t.Errorf("DefaultDistro = %q", DefaultDistro())
	}
	if BaseRecipeName() != "ubuntu24/base" {
		t.Errorf("BaseRecipeName = %q", BaseRecipeName())
	}

	// Sticky: a later upstream default does not revise what was recorded.
	settingstest.Override(t, "default_distro", "ubuntu22")
	if got, err := EnsureDefaultDistro(cat); err != nil || got != (RecordedDistro{Name: "ubuntu22"}) {
		t.Errorf("EnsureDefaultDistro overwrote a recorded distro: %+v, %v", got, err)
	}
	if def := SourceDefaultDistro(cat); def != "ubuntu24" {
		t.Errorf("SourceDefaultDistro = %q, want the source's newer recommendation", def)
	}
}

// A source that cannot be read may name another distro, so a later source's is not saved.
func TestEnsureDefaultDistroWithAnUnreadableSource(t *testing.T) {
	withAllTiers(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	settingstest.Override(t, "default_distro", "")
	t.Cleanup(func() { recommendedDistro = "" })
	down := &catalog.Source{Name: "lab", DescriptorUnread: errors.New("connection refused")}
	cnt := &catalog.Source{Name: "cnt", Desc: catalog.Descriptor{DefaultDistro: "ubuntu24"}}

	if _, err := EnsureDefaultDistro(catalog.Catalog{down}); !errors.Is(err, ErrNoDefaultDistro) || !strings.Contains(err.Error(), "lab") {
		t.Errorf("err = %v, want ErrNoDefaultDistro naming lab", err)
	}
	if _, err := EnsureDefaultDistro(catalog.Catalog{{Name: "plain"}}); !errors.Is(err, ErrNoDefaultDistro) {
		t.Errorf("no source names one: err = %v", err)
	}
	got, err := EnsureDefaultDistro(catalog.Catalog{down, cnt})
	if err != nil || got.Name != "ubuntu24" || got.Unsaved == nil {
		t.Errorf("got %+v, %v, want ubuntu24 unsaved", got, err)
	}
	if path, _ := GetUserConfigPath(); ReadConfigKey(path, "default_distro") != "" {
		t.Error("the distro was saved")
	}
}
