package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/config"
)

// config init writes the distro the sources name, in a container too, where it says nothing about a scheduler.
func TestConfigInitInsideAContainer(t *testing.T) {
	t.Setenv("CNT_LEVEL", "1")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	source := t.TempDir()
	if err := os.Mkdir(filepath.Join(source, "recipes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "source.json"), []byte(`{"schema_version":1,"default_distro":"ubuntu22"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	path, err := config.GetUserConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := config.WriteLayerSourceList(path, []catalog.Spec{{Name: "cnt", Base: source}}); err != nil {
		t.Fatal(err)
	}
	saved := initLayer
	t.Cleanup(func() { initLayer = saved })

	out, err := captureStderr(t, "config", "init", "-l", "user")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := config.ReadConfigKey(path, "default_distro"); got != "ubuntu22" {
		t.Errorf("default_distro = %q, want ubuntu22\n%s", got, out)
	}
	if strings.Contains(strings.ToLower(out), "scheduler") {
		t.Errorf("it speaks of a scheduler:\n%s", out)
	}
}
