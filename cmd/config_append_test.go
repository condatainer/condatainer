package cmd

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/condatainer/condatainer/internal/config"
)

// Adding a value keeps the values that the written list hides, and only those.
func TestConfigAppendStartsFromTheHiddenList(t *testing.T) {
	for name, tc := range map[string]struct {
		user, root, layer, key, value string
		want                          []string
	}{
		"default":                      {"", "", "user", "channels", "nvidia", []string{"conda-forge", "bioconda", "nvidia"}},
		"lower layer":                  {"", "channels: [a, b]", "user", "channels", "nvidia", []string{"a", "b", "nvidia"}},
		"never a higher layer":         {"channels: [mine]", "", "cnt-root", "channels", "nvidia", []string{"conda-forge", "bioconda", "nvidia"}},
		"own list":                     {"channels: [mine]", "channels: [a]", "user", "channels", "nvidia", []string{"mine", "nvidia"}},
		"moved within the default":     {"", "", "user", "channels", "conda-forge", []string{"bioconda", "conda-forge"}},
		"default of a merged list":     {"", "", "user", "host_run.launch", "exec", []string{"helper", "exec"}},
		"merged list set in any layer": {"", "bind: [/a]", "user", "bind", "/b", []string{"/b"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			userPath, err := config.GetUserConfigPath()
			if err != nil {
				t.Fatal(err)
			}
			paths := map[string]string{"user": userPath, "cnt-root": config.GetRootConfigPath()}
			for layer, text := range map[string]string{"user": tc.user, "cnt-root": tc.root} {
				if err := os.MkdirAll(filepath.Dir(paths[layer]), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(paths[layer], []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(func() {
				os.Remove(paths["cnt-root"])
				os.Remove(paths["user"])
				config.LoadLayers()
				setLayer = ""
			})
			config.LoadLayers()
			setLayer = tc.layer
			addToList(tc.key, tc.value, false)
			if got := config.ReadConfigSliceKey(paths[tc.layer], tc.key); !slices.Equal(got, tc.want) {
				t.Errorf("%s = %v, want %v", tc.key, got, tc.want)
			}
		})
	}
}
