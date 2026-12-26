package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/config"
)

// A value written where a variable or a higher layer hides it is reported.
func TestWarnHidden(t *testing.T) {
	for name, tc := range map[string]struct {
		key, value, layer, env string
		want                   string
	}{
		"in effect":            {"build.ncpu", "8", "user", "", ""},
		"higher layer":         {"build.ncpu", "8", "cnt-root", "", "user layer"},
		"variable":             {"build.ncpu", "8", "user", "4", "CNT_CONFIG_BUILD_NCPU"},
		"replaced list":        {"channels", "[a]", "cnt-root", "", "user layer"},
		"merged list":          {"bind", "[/a]", "cnt-root", "", ""},
		"merged list variable": {"bind", "[/a]", "user", "/b", "CNT_CONFIG_BIND"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			t.Setenv("CNT_CONFIG_"+strings.ToUpper(strings.ReplaceAll(tc.key, ".", "_")), tc.env)
			path, err := config.GetUserConfigPath()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tc.key+": "+tc.value+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Remove(path); config.LoadLayers() })
			got := captureFile(t, &os.Stderr, func() { warnHidden(tc.key, tc.layer) })
			if tc.want == "" && got != "" || !strings.Contains(got, tc.want) {
				t.Errorf("printed %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCheckRecipeExistsNamesAnUnreadableSource(t *testing.T) {
	old := config.Global.Sources
	t.Cleanup(func() { config.Global.Sources = old; config.ResetCatalog() })
	empty := t.TempDir()
	if err := os.Mkdir(filepath.Join(empty, "recipes"), 0o755); err != nil {
		t.Fatal(err)
	}
	for base, want := range map[string]string{empty: "no recipe x/base", "http://127.0.0.1:1/x": "source lab cannot be read"} {
		config.Global.Sources = []catalog.Spec{{Name: "lab", Base: base}}
		config.ResetCatalog()
		if err := checkRecipeExists(t.Context(), "x/base"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", base, err, want)
		}
	}
}
