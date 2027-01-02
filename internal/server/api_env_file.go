package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/runtime/container"
	"github.com/condatainer/condatainer/internal/utils"
)

// maxEnvFile is the most a .env may hold to be edited here.
const maxEnvFile = 256 << 10

// handleEnvFile serves GET and PUT /api/env/file: the text of the .env beside a writable overlay, there or not.
//   - GET ?path=...&cwd=... returns the text, empty for a missing file, and whether it can be saved.
//   - PUT {path, cwd, was, text} replaces it. was is the text GET returned, and a file that holds another is a 409.
//   - POST {path, cwd, was, text, helper} checks the same and writes nothing, for a start that writes it later.
//     It returns the text as an envPreview, what it sets, and the helper's variables that the start still adds.
//   - A line that cannot be read is a 422 that names it.
func (s *srv) handleEnvFile(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		file, ok := envFile(w, r.URL.Query().Get("path"), r.URL.Query().Get("cwd"))
		if !ok {
			return
		}
		info, err := os.Stat(file)
		if err == nil && (!info.Mode().IsRegular() || info.Size() > maxEnvFile) {
			http.Error(w, filepath.Base(file)+" is too large or not a text file", http.StatusUnprocessableEntity)
			return
		}
		var text []byte
		if err == nil {
			text, err = os.ReadFile(file)
		}
		if err != nil && !os.IsNotExist(err) {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		writeJSON(w, map[string]any{"file": file, "text": string(text), "writable": envFileWritable(file)})

	case http.MethodPut, http.MethodPost:
		var req struct {
			Path   string `json:"path"`
			CWD    string `json:"cwd"`
			Was    string `json:"was"`
			Text   string `json:"text"`
			Helper string `json:"helper"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8*maxEnvFile)).Decode(&req); err != nil || len(req.Text) > maxEnvFile {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		file, ok := envFile(w, req.Path, req.CWD)
		if !ok {
			return
		}
		img := strings.TrimSuffix(file, ".env")
		answer := map[string]any{"ok": true}
		var err error
		if r.Method == http.MethodPut {
			err = container.ReplaceEnvFile(img, req.Was, req.Text)
		} else {
			var sets, add []meta.EnvVar
			var sidecar container.EnvSidecar
			sidecar, sets, add, err = container.PlanEnvFile(img, req.Was, req.Text, helperEnvVars(req.Helper))
			answer["env"] = envPreview{Vars: envRows(sidecar.Vars), Unset: sidecar.Unset, Writable: true}
			answer["sets"], answer["variables"] = assignments(sets), assignments(add)
		}
		var bad *notation.FileError
		switch {
		case err == nil:
			writeJSON(w, answer)
		case errors.As(err, &bad):
			http.Error(w, problemLines(bad.Problems), http.StatusUnprocessableEntity)
		case errors.Is(err, container.ErrEnvChanged):
			http.Error(w, filepath.Base(file)+" changed after you opened it. Copy your text, click Cancel, then edit the file again.", http.StatusConflict)
		default:
			http.Error(w, err.Error(), http.StatusForbidden)
		}

	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// envFile is the .env of the writable overlay at path, read under cwd. Any other path is answered with a 400.
func envFile(w http.ResponseWriter, path, cwd string) (file string, ok bool) {
	path = envPath(path, cwd)
	if path == "" || !utils.IsImg(path) {
		http.Error(w, "the path must name a writable overlay (.img)", http.StatusBadRequest)
		return "", false
	}
	return path + ".env", true
}

// envPreview is what the .env of a writable overlay says, for a page that shows it without its text.
type envPreview struct {
	Vars     []envRow `json:"vars"`
	Unset    []string `json:"unset"`
	Problems string   `json:"problems,omitempty"` // the lines that cannot be read
	Writable bool     `json:"writable"`
}

// envRow is one variable as NAME=value, with its ## note.
type envRow struct {
	Set  string `json:"set"`
	Note string `json:"note,omitempty"`
}

// readEnvPreview reads the .env beside img. A missing one is empty, and one that cannot be read says so in Problems.
func readEnvPreview(img string) envPreview {
	sidecar, problems, err := container.ReadEnvSidecar(img)
	p := envPreview{Vars: envRows(sidecar.Vars), Unset: sidecar.Unset, Writable: envFileWritable(img + ".env")}
	if err != nil {
		p.Problems = err.Error()
		return p
	}
	var bad []*notation.Error
	for _, problem := range problems {
		var e *notation.Error
		if errors.As(problem, &e) {
			bad = append(bad, e)
		}
	}
	p.Problems = problemLines(bad)
	return p
}

func envRows(vars []meta.EnvVar) []envRow {
	rows := make([]envRow, len(vars))
	for i, v := range vars {
		rows[i] = envRow{Set: notation.FormatAssignment(v.Key, v.Value, ""), Note: v.Note}
	}
	return rows
}

// envFileWritable reports whether file can be replaced, or created when it is missing.
func envFileWritable(file string) bool {
	if !utils.CanWriteToDir(filepath.Dir(file)) {
		return false
	}
	_, err := os.Stat(file)
	return os.IsNotExist(err) || err == nil && utils.CanWriteToFile(file)
}

// putEnvFile is container.ReplaceEnvFile with an undo, for a start that may still be refused.
//   - undo puts the earlier text back, and removes a file that was not there. A file that changed since is left alone.
func putEnvFile(img, was, text string) (undo func(), err error) {
	file := img + ".env"
	_, statErr := os.Lstat(file)
	if err := container.ReplaceEnvFile(img, was, text); err != nil {
		return nil, err
	}
	written, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	return func() {
		if container.ReplaceEnvFile(img, string(written), was) == nil && os.IsNotExist(statErr) {
			os.Remove(file) //nolint:errcheck
		}
	}, nil
}

// helperEnvVars are the #ENV_VAR: lines of the helper called name, none when there is no such helper.
func helperEnvVars(name string) []meta.EnvVar {
	script, err := config.FindHelperScript(name)
	if err != nil {
		return nil
	}
	h, _ := helperscript.Read(script)
	return h.EnvVars
}

// assignments is each variable as NAME=value.
func assignments(vars []meta.EnvVar) []string {
	out := []string{}
	for _, v := range vars {
		out = append(out, notation.FormatAssignment(v.Key, v.Value, ""))
	}
	return out
}

// problemLines is each problem as "Line 5: there is no =", one on each line.
func problemLines(problems []*notation.Error) string {
	lines := make([]string, len(problems))
	for i, p := range problems {
		lines[i] = fmt.Sprintf("Line %d: %s", p.Line, p.Message())
	}
	return strings.Join(lines, "\n")
}
