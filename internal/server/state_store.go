package server

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/condatainer/condatainer/internal/utils"
)

// jsonStore persists a single JSON value of type T to a file.
//   - It holds small pieces of dashboard state, such as bookmarks, under the user's state dir.
//   - Requests that update it at once each keep their change.
type jsonStore[T any] struct {
	path string
}

// newJSONStore returns a store backed by the file at path.
func newJSONStore[T any](path string) *jsonStore[T] {
	return &jsonStore[T]{path: path}
}

// Load reads the current value. A file that does not exist yet or is empty holds the zero value of T.
func (s *jsonStore[T]) Load() (T, error) {
	data, err := os.ReadFile(s.path)
	if err != nil && !os.IsNotExist(err) {
		var zero T
		return zero, err
	}
	return s.parse(data)
}

func (s *jsonStore[T]) parse(data []byte) (T, error) {
	var v, zero T
	if len(bytes.TrimSpace(data)) == 0 {
		return zero, nil
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return zero, err
	}
	return v, nil
}

// Update applies fn to the current value, which it changes in place, and writes the result back.
//   - Returns the updated value.
//   - If fn returns an error, the file is left untouched.
func (s *jsonStore[T]) Update(fn func(*T) error) (T, error) {
	var result, zero T
	if err := os.MkdirAll(filepath.Dir(s.path), utils.PermDir); err != nil {
		return zero, err
	}
	err := utils.UpdateFile(s.path, utils.PermFile, func(old []byte) ([]byte, error) {
		v, err := s.parse(old)
		if err != nil {
			return nil, err
		}
		if err := fn(&v); err != nil {
			return nil, err
		}
		result = v
		return json.MarshalIndent(v, "", "  ")
	})
	if err != nil {
		return zero, err
	}
	return result, nil
}
