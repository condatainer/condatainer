package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/condatainer/condatainer/internal/config"
)

func TestOverlaysListNamesTheLayer(t *testing.T) {
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	t.Setenv("SCRATCH", "")
	userImages := filepath.Join(config.GetUserDataDir(), "images")
	elsewhere := filepath.Join(t.TempDir(), "images")

	tests := []struct {
		name string
		dir  string
		want string
	}{
		{"user layer", userImages, string(config.LayerUser)},
		{"no layer", elsewhere, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.MkdirAll(tc.dir, 0o775); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(tc.dir, "foo--1.0.sqf"), []byte("x"), 0o664); err != nil {
				t.Fatal(err)
			}
			setTestImagesDir(t, tc.dir)

			w := httptest.NewRecorder()
			(&srv{}).handleOverlaysList(w, httptest.NewRequest(http.MethodGet, "/api/overlays", nil))
			var got []struct {
				Name  string `json:"name"`
				Layer string `json:"layer"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatalf("bad body %q: %v", w.Body.String(), err)
			}
			if len(got) != 1 || got[0].Name != "foo/1.0" {
				t.Fatalf("entries = %+v, want foo/1.0", got)
			}
			if got[0].Layer != tc.want {
				t.Errorf("layer = %q, want %q", got[0].Layer, tc.want)
			}
		})
	}
}

func TestOverlaysListSaysWhyDeleteIsBlocked(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write anywhere")
	}
	list := func(t *testing.T, dir string) string {
		t.Helper()
		setTestImagesDir(t, dir)
		w := httptest.NewRecorder()
		(&srv{}).handleOverlaysList(w, httptest.NewRequest(http.MethodGet, "/api/overlays", nil))
		var got []struct {
			Protected string `json:"protected"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got) != 1 {
			t.Fatalf("body %q: %v", w.Body.String(), err)
		}
		return got[0].Protected
	}
	newDir := func(t *testing.T) (dir, file string) {
		dir = t.TempDir()
		file = filepath.Join(dir, "foo--1.0.sqf")
		if err := os.WriteFile(file, []byte("x"), 0o664); err != nil {
			t.Fatal(err)
		}
		return dir, file
	}

	t.Run("removable", func(t *testing.T) {
		dir, _ := newDir(t)
		if got := list(t, dir); got != "" {
			t.Errorf("protected = %q, want none", got)
		}
	})
	t.Run("write-protected image", func(t *testing.T) {
		dir, file := newDir(t)
		if err := os.Chmod(file, 0o444); err != nil {
			t.Fatal(err)
		}
		if got := list(t, dir); got != "The overlay is write-protected" {
			t.Errorf("protected = %q", got)
		}
	})
	t.Run("read-only folder", func(t *testing.T) {
		dir, _ := newDir(t)
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Chmod(dir, 0o755) }) //nolint:errcheck
		if got := list(t, dir); got != "The folder is read-only" {
			t.Errorf("protected = %q", got)
		}
	})
}

// A relative path is checked under the working directory, not where the server runs.
func TestEnvCheckReadsARelativePathFromCWD(t *testing.T) {
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, "x.img"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	(&srv{}).handleEnvCheck(rec, httptest.NewRequest(http.MethodGet, "/api/env/check?path=x.img&cwd="+cwd, nil))
	var st struct {
		Exists bool `json:"exists"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil || !st.Exists {
		t.Errorf("body = %s, err = %v, want the file in cwd to exist", rec.Body, err)
	}
}

// The check lists the helper's variables that the .env does not decide. With no helper named it lists none.
func TestEnvCheckNamesTheVariablesAStartAdds(t *testing.T) {
	cwd, scripts := t.TempDir(), t.TempDir()
	for path, text := range map[string]string{
		filepath.Join(cwd, "x.img"):     "",
		filepath.Join(cwd, "x.img.env"): "MINE=1\n",
		filepath.Join(scripts, "ide"):   "#!/bin/bash\n#ENV_VAR: MINE value=2\n#ENV_VAR: R_LIBS_USER value=/cnt_pkg/R/%v desc='R packages'\n",
	} {
		if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	old := config.GlobalDataPaths.HelperScriptsDirs
	config.GlobalDataPaths.HelperScriptsDirs = []string{scripts}
	t.Cleanup(func() { config.GlobalDataPaths.HelperScriptsDirs = old })

	for query, want := range map[string][]string{"path=x.img&helper=ide": {"R_LIBS_USER=/cnt_pkg/R/%v"}, "path=new.img&helper=ide": {"MINE=2", "R_LIBS_USER=/cnt_pkg/R/%v"}, "path=x.img&helper=": nil} {
		rec := httptest.NewRecorder()
		(&srv{}).handleEnvCheck(rec, httptest.NewRequest(http.MethodGet, "/api/env/check?"+query+"&cwd="+cwd, nil))
		var st struct {
			Variables []string `json:"variables"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil || !slices.Equal(st.Variables, want) {
			t.Errorf("%s: body = %s, err = %v, want %v", query, rec.Body, err, want)
		}
	}
}
