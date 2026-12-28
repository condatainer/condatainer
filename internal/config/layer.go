package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/utils"
	"go.yaml.in/yaml/v3"
)

// Layer is one config file. Keys are dotted, case-insensitive, and may be written nested or flat.
type Layer struct {
	Path string
	Type string // "user", "extra-root", "cnt-root"
	root *yaml.Node
}

// ReadLayer reads the config file at path as a layer of the given type.
func ReadLayer(path, typ string) (*Layer, error) { return readLayer(path, typ) }

// Line returns the line of key's value in the file, or 0 when the key is not set.
func (l *Layer) Line(key string) int {
	if n := lookup(l.root, splitKey(key)); n != nil {
		return n.Line
	}
	return 0
}

// BadFileError reports a config file that exists and cannot be read.
type BadFileError struct {
	Path   string
	Line   int // 0 when the reason has no line
	Reason string
}

func (e *BadFileError) Error() string { return e.Where() + ": " + e.Reason }

// Where is the file, with the line when there is one.
func (e *BadFileError) Where() string {
	if e.Line == 0 {
		return e.Path
	}
	return fmt.Sprintf("%s:%d", e.Path, e.Line)
}

var yamlErrorLine = regexp.MustCompile(`^yaml: (?:line (\d+): )?`)

// badFile turns an error of reading or parsing the file at path into a BadFileError.
func badFile(path string, err error) *BadFileError {
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return &BadFileError{Path: path, Reason: pathErr.Err.Error()}
	}
	text := err.Error()
	m := yamlErrorLine.FindStringSubmatch(text)
	if m == nil {
		return &BadFileError{Path: path, Reason: text}
	}
	line, _ := strconv.Atoi(m[1])
	return &BadFileError{Path: path, Line: line, Reason: "not valid YAML: " + strings.TrimPrefix(text, m[0])}
}

// readLayer parses the file at path. An empty file is an empty layer.
//   - A missing file is fs.ErrNotExist, and one that cannot be read or parsed is a BadFileError.
func readLayer(path, typ string) (*Layer, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err != nil {
		return nil, badFile(path, err)
	}
	_, root, err := parseRoot(data)
	if err != nil {
		return nil, badFile(path, err)
	}
	return &Layer{Path: path, Type: typ, root: root}, nil
}

// parseRoot returns the document node and its top-level mapping, creating both for an empty file.
func parseRoot(data []byte) (doc, root *yaml.Node, err error) {
	doc = &yaml.Node{}
	if err := yaml.Unmarshal(data, doc); err != nil {
		return nil, nil, err
	}
	newMap := func() *yaml.Node { return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"} }
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		root = newMap()
		return &yaml.Node{Kind: yaml.DocumentNode, HeadComment: comments(data), Content: []*yaml.Node{root}}, root, nil
	}
	root = deref(doc.Content[0])
	if root.Kind == yaml.ScalarNode && root.Tag == "!!null" {
		root = newMap()
		doc.Content[0] = root
	}
	if root.Kind != yaml.MappingNode {
		return nil, nil, errors.New("not a list of `key: value` settings")
	}
	return doc, root, nil
}

// comments returns the text of a file that holds comments only, which the YAML reader drops.
func comments(data []byte) string {
	var out []string
	for line := range strings.Lines(string(data)) {
		if line = strings.TrimSpace(line); line == "" || strings.HasPrefix(line, "#") {
			out = append(out, line)
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func deref(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	return n
}

// childIndex returns the index in m.Content of the value stored under name, or -1.
func childIndex(m *yaml.Node, name string) int {
	if m == nil || m.Kind != yaml.MappingNode {
		return -1
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if strings.EqualFold(m.Content[i].Value, name) {
			return i + 1
		}
	}
	return -1
}

// lookup finds the value of a dotted key, trying the longest flat prefix first.
func lookup(m *yaml.Node, parts []string) *yaml.Node {
	m = deref(m)
	for i := len(parts); i >= 1; i-- {
		idx := childIndex(m, strings.Join(parts[:i], "."))
		if idx < 0 {
			continue
		}
		val := deref(m.Content[idx])
		if i == len(parts) {
			return val
		}
		if n := lookup(val, parts[i:]); n != nil {
			return n
		}
	}
	return nil
}

func splitKey(key string) []string { return strings.Split(strings.ToLower(key), ".") }

// value returns the decoded value of key. A missing key and a null value are both unset.
func (l *Layer) value(key string) (any, bool) {
	n := lookup(l.root, splitKey(key))
	if n == nil {
		return nil, false
	}
	var v any
	if err := n.Decode(&v); err != nil || v == nil {
		return nil, false
	}
	return v, true
}

// Name returns the layer's type, for reports.
func (l *Layer) Name() string { return l.Type }

// Text returns a scalar key as text. A list or an unset key is false.
func (l *Layer) Text(key string) (string, bool) {
	v, ok := l.value(key)
	switch v.(type) {
	case []any, map[string]any:
		return "", false
	}
	return toString(v), ok
}

// List returns a list key. A plain string splits on whitespace. Any other value that is not a list is false.
func (l *Layer) List(key string) ([]string, bool) {
	v, _ := l.value(key)
	switch v.(type) {
	case []any, string:
		return toStringSlice(v), true
	}
	return nil, false
}

// raw returns the decoded value of key as YAML produced it.
func (l *Layer) raw(key string) any { v, _ := l.value(key); return v }

// InConfig reports whether key is explicitly set in this file.
func (l *Layer) InConfig(key string) bool { _, ok := l.value(key); return ok }

// GetString returns key as a string, "" when unset.
func (l *Layer) GetString(key string) string { v, _ := l.value(key); return toString(v) }

// GetBool returns key as a bool, false when unset or not a boolean.
func (l *Layer) GetBool(key string) bool { v, _ := l.value(key); return toBool(v) }

// GetInt returns key as an int, 0 when unset or not a number.
func (l *Layer) GetInt(key string) int { v, _ := l.value(key); return toInt(v) }

// GetStringSlice returns key as a list. A plain string splits on whitespace.
func (l *Layer) GetStringSlice(key string) []string { v, _ := l.value(key); return toStringSlice(v) }

// Keys returns every dotted key set in the file, flattened to the leaves. A repeat is left out.
func (l *Layer) Keys() []string {
	keys, _ := l.scan()
	return keys
}

// Repeat is a key or a section that is written again. Only the first one is read.
type Repeat struct {
	Key  string
	Line int
	Read int // the line of the one that is read
}

// Repeats returns every repeat in the file.
func (l *Layer) Repeats() []Repeat {
	_, repeats := l.scan()
	return repeats
}

// scan walks the file and splits what lookup finds from what it never reaches.
func (l *Layer) scan() (keys []string, repeats []Repeat) {
	var walk func(m *yaml.Node, prefix string)
	walk = func(m *yaml.Node, prefix string) {
		for i := 0; i+1 < len(m.Content); i += 2 {
			at, name := m.Content[i], prefix+strings.ToLower(m.Content[i].Value)
			if first := childIndex(m, at.Value) - 1; first != i {
				repeats = append(repeats, Repeat{Key: name, Line: at.Line, Read: m.Content[first].Line})
				continue
			}
			v := deref(m.Content[i+1])
			if v.Kind == yaml.MappingNode && len(v.Content) > 0 {
				walk(v, name+".")
				continue
			}
			if read := lookup(l.root, splitKey(name)); read != nil && read != v {
				repeats = append(repeats, Repeat{Key: name, Line: at.Line, Read: read.Line})
				continue
			}
			keys = append(keys, name)
		}
	}
	walk(deref(l.root), "")
	return keys, repeats
}

func toString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case uint64:
		return strconv.FormatUint(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case time.Time:
		return x.String()
	}
	return ""
}

func toBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		b, _ := strconv.ParseBool(x)
		return b
	case int:
		return x != 0
	case int64:
		return x != 0
	case uint64:
		return x != 0
	case float64:
		return x != 0
	}
	return false
}

func toInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case uint64:
		return int(x)
	case float64:
		return int(x)
	case bool:
		if x {
			return 1
		}
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(x), 0, 0)
		return int(n)
	}
	return 0
}

func toStringSlice(v any) []string {
	switch x := v.(type) {
	case []any:
		out := make([]string, len(x))
		for i, e := range x {
			out[i] = toString(e)
		}
		return out
	case string:
		return strings.Fields(x)
	}
	return nil
}

// newValueNode encodes a Go value as a YAML node.
func newValueNode(value any) (*yaml.Node, error) {
	n := &yaml.Node{}
	if err := n.Encode(value); err != nil {
		return nil, err
	}
	return n, nil
}

// setKey stores value under a dotted key, replacing the node in place (and its trailing comment) when the key exists.
func setKey(root *yaml.Node, key string, value any) error {
	node, err := newValueNode(value)
	if err != nil {
		return err
	}
	return setKeyNode(root, key, node)
}

// setKeyNode is setKey for a value that is already a node.
func setKeyNode(root *yaml.Node, key string, node *yaml.Node) error {
	parts := splitKey(key)
	if replaceKey(root, parts, node) {
		return nil
	}
	m := root
	for _, p := range parts[:len(parts)-1] {
		idx := childIndex(m, p)
		if idx >= 0 && deref(m.Content[idx]).Kind == yaml.MappingNode {
			m = deref(m.Content[idx])
			continue
		}
		child := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		if idx >= 0 {
			m.Content[idx] = child
		} else {
			m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: p}, child)
		}
		m = child
	}
	last := parts[len(parts)-1]
	if idx := childIndex(m, last); idx >= 0 {
		replaceValue(m, idx, node)
		return nil
	}
	m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: last}, node)
	return nil
}

// replaceKey swaps the value of an existing key for node and reports whether the key was found.
func replaceKey(m *yaml.Node, parts []string, node *yaml.Node) bool {
	m = deref(m)
	for i := len(parts); i >= 1; i-- {
		idx := childIndex(m, strings.Join(parts[:i], "."))
		if idx < 0 {
			continue
		}
		if i == len(parts) {
			replaceValue(m, idx, node)
			return true
		}
		if replaceKey(m.Content[idx], parts[i:], node) {
			return true
		}
	}
	return false
}

// replaceValue puts node in the place of the value at m.Content[idx], with the comments of the old one.
//   - A list keeps its style, and every element that stays keeps its comments.
func replaceValue(m *yaml.Node, idx int, node *yaml.Node) {
	old := m.Content[idx]
	node.LineComment = old.LineComment
	if old.Kind == yaml.SequenceNode && node.Kind == yaml.SequenceNode && len(old.Content) > 0 {
		node.HeadComment, node.FootComment, node.Style = old.HeadComment, old.FootComment, old.Style
		left := slices.Clone(old.Content)
		for i, item := range node.Content {
			if j := slices.IndexFunc(left, func(n *yaml.Node) bool { return sameElement(n, item) }); j >= 0 {
				node.Content[i] = left[j]
				left = slices.Delete(left, j, j+1)
			}
		}
	}
	m.Content[idx] = node
}

// sameElement reports whether two list elements read as the same value.
//   - A source counts as the same when its path differs only by a slash at the end.
func sameElement(a, b *yaml.Node) bool {
	a, b = deref(a), deref(b)
	switch {
	case a.Kind != b.Kind:
		return false
	case a.Kind == yaml.ScalarNode:
		return a.Value == b.Value
	case a.Kind == yaml.MappingNode && len(a.Content) == 2 && len(b.Content) == 2:
		return a.Content[0].Value == b.Content[0].Value &&
			strings.TrimRight(a.Content[1].Value, "/") == strings.TrimRight(b.Content[1].Value, "/")
	}
	return false
}

// deleteKey removes a dotted key and any parent mapping it leaves empty. It reports whether the key was found.
func deleteKey(m *yaml.Node, parts []string) bool {
	m = deref(m)
	for i := len(parts); i >= 1; i-- {
		idx := childIndex(m, strings.Join(parts[:i], "."))
		if idx < 0 {
			continue
		}
		if i == len(parts) {
			m.Content = append(m.Content[:idx-1], m.Content[idx+1:]...)
			return true
		}
		child := deref(m.Content[idx])
		if child.Kind == yaml.MappingNode && deleteKey(child, parts[i:]) {
			if len(child.Content) == 0 {
				m.Content = append(m.Content[:idx-1], m.Content[idx+1:]...)
			}
			return true
		}
	}
	return false
}

// editLayerFile applies edit to the config file at path under an exclusive lock and writes the result back in place.
//   - A missing file is created.
//   - The write keeps the file's owner and mode, which a shared config file needs.
//   - A held lock is retried for a few seconds.
func editLayerFile(path string, edit func(root *yaml.Node) error) error {
	if err := utils.MkdirAllShared(filepath.Dir(path)); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, utils.PermFile)
	if err != nil {
		return fmt.Errorf("failed to write config to %s: %w", path, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	lock, err := utils.WaitLockOpenFile(ctx, f, true, nil)
	if err != nil {
		f.Close()
		return fmt.Errorf("failed to lock config %s: %w", path, err)
	}
	defer lock.Close()

	data, err := io.ReadAll(f)
	if err != nil {
		return fmt.Errorf("failed to read config %s: %w", path, err)
	}
	doc, root, err := parseRoot(data)
	if err != nil {
		return fmt.Errorf("failed to read config %s: %w", path, err)
	}
	if len(root.Content) == 0 {
		root.Style = 0 // an emptied file holds {}, which would keep every later key on that line
	}
	if err := edit(root); err != nil {
		return err
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return fmt.Errorf("failed to encode config %s: %w", path, err)
	}
	if err := enc.Close(); err != nil {
		return err
	}
	if err := overwrite(f, data, buf.Bytes()); err != nil {
		return fmt.Errorf("failed to write config %s: %w", path, err)
	}
	utils.ShareWithParentGroup(path)
	return nil
}

// overwrite replaces old, the content of f, with text.
//   - The file is never empty in between, since other commands read it without a lock. A shorter text is filled up with blank lines, which are cut off last.
//   - When the write fails, as with a full quota, old is put back.
func overwrite(f *os.File, old, text []byte) error {
	full := text
	if missing := len(old) - len(text); missing > 0 {
		full = append(slices.Clone(text), bytes.Repeat([]byte("\n"), missing)...)
	}
	_, err := f.WriteAt(full, 0)
	if err == nil {
		err = f.Sync() // NFS reports a full quota here
	}
	if err != nil {
		f.WriteAt(old, 0)           //nolint:errcheck // the first error is the one to report
		f.Truncate(int64(len(old))) //nolint:errcheck
		return err
	}
	return f.Truncate(int64(len(text)))
}
