package source

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/helper"
	"github.com/condatainer/condatainer/internal/utils"
)

// Indexed is what writing an index found and changed.
type Indexed struct {
	Recipes int
	Helpers int
	Changed []string // the files written, as a finding names a file; none when the index was already current
}

// Index reads the source at root and writes its index files under index/, when no file has an error.
//   - Each of recipes.json.gz and helpers.json.gz is written with the plain .json beside it, which no client reads.
//   - A file is left alone when it already holds the same index.
//   - A source with problems gets the Result and nothing written.
func Index(root string) (Result, Indexed, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return Result{}, Indexed{}, err
	}
	info, err := os.Stat(abs)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Result{}, Indexed{}, fmt.Errorf("%w: %s", ErrNoPath, root)
	case err != nil:
		return Result{}, Indexed{}, err
	case !info.IsDir():
		return Result{}, Indexed{}, fmt.Errorf("%w: %s is a file", ErrNoSource, root)
	}
	if !isDir(filepath.Join(abs, catalog.RecipesDir)) && !isDir(filepath.Join(abs, catalog.HelpersDir)) {
		return Result{}, Indexed{}, fmt.Errorf("%w: %s holds no %s/ or %s/", ErrNoSource, display(abs), catalog.RecipesDir, catalog.HelpersDir)
	}
	files, err := collect([]string{root}, "", nil)
	if err != nil {
		return Result{}, Indexed{}, err
	}
	read, res, err := scan(files, LevelRetired)
	if err != nil || res.Errors() > 0 {
		return res, Indexed{}, err
	}

	recipes := map[string]*recipe.Entry{}
	helpers := map[string]helper.RemoteScriptEntry{}
	for _, s := range read {
		switch {
		case s.recipe != nil:
			recipes[s.recipe.Name] = &s.recipe.Entry
		case s.kind == KindHelper:
			sum := sha256.Sum256(s.text)
			helpers[filepath.Base(s.path)] = helper.RemoteScriptEntry{
				Path:        catalog.HelpersDir + "/" + filepath.Base(s.path),
				Description: s.desc,
				SHA256:      hex.EncodeToString(sum[:]),
				MinVersion:  s.min,
			}
		}
	}

	out := Indexed{Recipes: len(recipes), Helpers: len(helpers)}
	for _, member := range []struct {
		name    string
		gz      string
		entries any
	}{
		{"recipes", catalog.RecipeIndex, recipes},
		{"helpers", catalog.HelperIndex, helpers},
	} {
		text, err := indexText(member.name, member.entries)
		if err != nil {
			return res, Indexed{}, err
		}
		gzPath := filepath.Join(abs, filepath.FromSlash(member.gz))
		changed, err := writeIndex(gzPath, text)
		if err != nil {
			return res, Indexed{}, err
		}
		for _, p := range changed {
			out.Changed = append(out.Changed, display(p))
		}
	}
	return res, out, nil
}

// indexText is the document of one index: schema_version, then the entries under member.
//   - Keys are sorted, an object is on several lines and a list on one, so a change shows as a short diff.
func indexText(member string, entries any) ([]byte, error) {
	var raw bytes.Buffer
	enc := json.NewEncoder(&raw)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(entries); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(&raw)
	dec.UseNumber()
	var tree any
	if err := dec.Decode(&tree); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	fmt.Fprintf(&out, "{\n  \"schema_version\": %d,\n  %q: ", catalog.IndexSchemaVersion, member)
	if err := render(&out, tree, 1); err != nil {
		return nil, err
	}
	out.WriteString("\n}\n")
	return out.Bytes(), nil
}

// render writes a decoded JSON value: an object over several lines and a list on one.
func render(w *bytes.Buffer, v any, level int) error {
	m, ok := v.(map[string]any)
	if !ok {
		return compact(w, v)
	}
	if len(m) == 0 {
		w.WriteString("{}")
		return nil
	}
	pad := strings.Repeat("  ", level+1)
	w.WriteString("{\n")
	for i, k := range slices.Sorted(maps.Keys(m)) {
		if i > 0 {
			w.WriteString(",\n")
		}
		w.WriteString(pad)
		if err := compact(w, k); err != nil {
			return err
		}
		w.WriteString(": ")
		if err := render(w, m[k], level+1); err != nil {
			return err
		}
	}
	w.WriteByte('\n')
	w.WriteString(strings.Repeat("  ", level))
	w.WriteByte('}')
	return nil
}

// compact writes a value on one line.
func compact(w *bytes.Buffer, v any) error {
	switch v := v.(type) {
	case map[string]any:
		w.WriteByte('{')
		for i, k := range slices.Sorted(maps.Keys(v)) {
			if i > 0 {
				w.WriteString(", ")
			}
			if err := compact(w, k); err != nil {
				return err
			}
			w.WriteString(": ")
			if err := compact(w, v[k]); err != nil {
				return err
			}
		}
		w.WriteByte('}')
	case []any:
		w.WriteByte('[')
		for i, e := range v {
			if i > 0 {
				w.WriteString(", ")
			}
			if err := compact(w, e); err != nil {
				return err
			}
		}
		w.WriteByte(']')
	default:
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(v); err != nil {
			return err
		}
		w.Write(bytes.TrimRight(buf.Bytes(), "\n"))
	}
	return nil
}

// writeIndex writes text to the plain file beside gzPath and, compressed, to gzPath. It reports the files it wrote.
//   - A file that already holds text, or whose compressed content does, is left as it is. A new compressor may not give the bytes of an old one.
func writeIndex(gzPath string, text []byte) ([]string, error) {
	if err := utils.MkdirAllShared(filepath.Dir(gzPath)); err != nil {
		return nil, err
	}
	var packed bytes.Buffer
	zw := gzip.NewWriter(&packed)
	if _, err := zw.Write(text); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}

	var changed []string
	plain := strings.TrimSuffix(gzPath, ".gz")
	if !holds(plain, text, false) {
		if err := writeFile(plain, text); err != nil {
			return nil, err
		}
		changed = append(changed, plain)
	}
	if !holds(gzPath, text, true) {
		if err := writeFile(gzPath, packed.Bytes()); err != nil {
			return nil, err
		}
		changed = append(changed, gzPath)
	}
	return changed, nil
}

// holds reports whether the file at path has the content text, read through gzip when packed.
func holds(path string, text []byte, packed bool) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var r io.Reader = f
	if packed {
		zr, err := gzip.NewReader(f)
		if err != nil {
			return false
		}
		defer zr.Close()
		r = zr
	}
	have, err := io.ReadAll(r)
	return err == nil && bytes.Equal(have, text)
}

// writeFile replaces path with data through a temporary file beside it.
func writeFile(path string, data []byte) error {
	tmp := fmt.Sprintf("%s.%d-%d.tmp", path, os.Getpid(), time.Now().UnixNano())
	f, err := utils.CreateFileWritable(tmp)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	utils.ShareWithParentGroup(path)
	return nil
}
