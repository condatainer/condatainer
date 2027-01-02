package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/config"
)

// The editor reads a .env that is not there as empty, writes it, and gets a status that says what stopped a save.
func TestEnvFile(t *testing.T) {
	cwd := t.TempDir()
	send := func(method, query, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		(&srv{}).handleEnvFile(rec, httptest.NewRequest(method, "/api/env/file?"+query, strings.NewReader(body)))
		return rec
	}
	save := func(path, was, text string) *httptest.ResponseRecorder {
		body, err := json.Marshal(map[string]string{"path": path, "cwd": cwd, "was": was, "text": text})
		if err != nil {
			t.Fatal(err)
		}
		return send(http.MethodPut, "", string(body))
	}
	file := filepath.Join(cwd, "x.img.env")
	opened := func(want string) {
		t.Helper()
		var got struct {
			File     string `json:"file"`
			Text     string `json:"text"`
			Writable bool   `json:"writable"`
		}
		rec := send(http.MethodGet, "path=x.img&cwd="+cwd, "")
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.File != file || got.Text != want || !got.Writable {
			t.Errorf("opened = %+v, %v, want the text %q", got, err, want)
		}
	}
	opened("")
	if rec := save("x.img", "", "A=1"); rec.Code != http.StatusOK {
		t.Fatalf("save = %d %s", rec.Code, rec.Body)
	}
	opened("A=1\n")
	for name, tc := range map[string]struct {
		rec  *httptest.ResponseRecorder
		code int
		says string
	}{
		"a bad line":   {save("x.img", "A=1\n", "A=1\noops\n"), http.StatusUnprocessableEntity, "Line 2: "},
		"another text": {save("x.img", "A=0\n", "A=2\n"), http.StatusConflict, "changed"},
		"a snapshot":   {save("x.sqf", "", "A=1\n"), http.StatusBadRequest, ".img"},
		"no folder":    {save("no/such/x.img", "", "A=1\n"), http.StatusForbidden, "no such file"},
	} {
		if tc.rec.Code != tc.code || !strings.Contains(tc.rec.Body.String(), tc.says) {
			t.Errorf("%s: %d %q, want %d with %q", name, tc.rec.Code, tc.rec.Body, tc.code, tc.says)
		}
	}
	if text, err := os.ReadFile(file); err != nil || string(text) != "A=1\n" {
		t.Errorf("the file = %q, %v, want it unchanged by the refused saves", text, err)
	}
}

// A start that is refused leaves the .env of a planned overlay as it found it: no file, or the earlier text.
func TestRefusedStartTakesPlannedVariablesBack(t *testing.T) {
	cwd, scripts := t.TempDir(), t.TempDir()
	// A required parameter that is not given refuses the start.
	if err := os.WriteFile(filepath.Join(scripts, "ide"), []byte("#!/bin/bash\n#PARAM: name desc='Needed'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := config.GlobalDataPaths.HelperScriptsDirs
	config.GlobalDataPaths.HelperScriptsDirs = []string{scripts}
	t.Cleanup(func() { config.GlobalDataPaths.HelperScriptsDirs = old })

	if err := os.WriteFile(filepath.Join(cwd, "there.img.env"), []byte("A=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, was := range map[string]string{"new.img": "", "there.img": "A=1\n"} {
		body, err := json.Marshal(map[string]any{"cwd": cwd, "overlay": name, "env_change": map[string]any{
			"create": true, "vars": map[string]string{"was": was, "text": "B=2\n"}}})
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		(&srv{ctx: t.Context()}).handleHelperStart(rec, httptest.NewRequest(http.MethodPost, "/api/helpers/ide/start", strings.NewReader(string(body))), "ide")
		if !strings.Contains(rec.Body.String(), "ERROR: ") {
			t.Fatalf("%s: the start was not refused: %s", name, rec.Body)
		}
		text, err := os.ReadFile(filepath.Join(cwd, name+".env"))
		if string(text) != was || os.IsNotExist(err) != (was == "") {
			t.Errorf("%s: the file = %q, %v, want %q as before", name, text, err, was)
		}
	}
}

// The preview has each variable with its note, the names left unset, and the lines that cannot be read.
func TestEnvCheckPreviewsTheEnvFile(t *testing.T) {
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, "x.img.env"), []byte("# mine\nA=1  ## first\nunset B\noops\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	preview := func(name string) *envPreview {
		rec := httptest.NewRecorder()
		(&srv{}).handleEnvCheck(rec, httptest.NewRequest(http.MethodGet, "/api/env/check?path="+name+"&cwd="+cwd, nil))
		var got struct {
			Env *envPreview `json:"env"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("%v: %s", err, rec.Body)
		}
		return got.Env
	}
	got := preview("x.img")
	want := &envPreview{Vars: []envRow{{Set: "A=1", Note: "first"}}, Unset: []string{"B"}, Problems: "Line 4: there is no =", Writable: true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("preview = %+v, want %+v", got, want)
	}
	if got := preview("x.sqf"); got != nil {
		t.Errorf("a snapshot has the preview %+v, want none", got)
	}
}
