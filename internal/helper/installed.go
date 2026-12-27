package helper

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/condatainer/condatainer/internal/utils"
)

const (
	installedFile   = ".installed.json"
	installedSchema = 1
)

// ErrInstalledSchema reports an installed record this build does not read.
var ErrInstalledSchema = errors.New("unsupported record of added helpers")

// InstalledEntry is one helper that `add` put in a directory.
type InstalledEntry struct {
	Source string `json:"source"` // handle of the source it came from
	SHA256 string `json:"sha256"` // of the script as added, hex
}

// Installed is the record of the helpers added to one helper-scripts directory.
type Installed struct {
	SchemaVersion int                       `json:"schema_version"`
	Helpers       map[string]InstalledEntry `json:"helpers"`
}

// ReadInstalled reads dir's record. A directory with none has an empty one.
//   - The version is read first. A newer one says to update.
func ReadInstalled(dir string) (*Installed, error) {
	data, err := os.ReadFile(filepath.Join(dir, installedFile))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	return parseInstalled(dir, data)
}

// parseInstalled decodes the content of dir's record. Empty content is an empty record.
func parseInstalled(dir string, data []byte) (*Installed, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return &Installed{SchemaVersion: installedSchema, Helpers: map[string]InstalledEntry{}}, nil
	}
	var rec Installed
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrInstalledSchema, installedFile, err)
	}
	if rec.SchemaVersion != installedSchema {
		hint := ""
		if rec.SchemaVersion > installedSchema {
			hint = "; update CondaTainer"
		}
		return nil, fmt.Errorf("%w: %s is schema_version %d (this build reads %d)%s",
			ErrInstalledSchema, filepath.Join(dir, installedFile), rec.SchemaVersion, installedSchema, hint)
	}
	if rec.Helpers == nil {
		rec.Helpers = map[string]InstalledEntry{}
	}
	return &rec, nil
}

// Lookup returns the entry for name, or false when none is recorded or its file is gone.
func (r *Installed) Lookup(dir, name string) (InstalledEntry, bool) {
	entry, ok := r.Helpers[name]
	if !ok {
		return InstalledEntry{}, false
	}
	if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
		return InstalledEntry{}, false
	}
	return entry, true
}

// UpdateInstalled reads dir's record under a lock, applies change, and writes it back atomically.
//   - Two writers, such as the CLI and the dashboard, each see the other's entry.
//   - A failed change writes nothing.
func UpdateInstalled(dir string, change func(*Installed) error) error {
	if err := utils.MkdirAllShared(dir); err != nil {
		return err
	}
	return utils.UpdateFile(filepath.Join(dir, installedFile), utils.PermFile, func(old []byte) ([]byte, error) {
		rec, err := parseInstalled(dir, old)
		if err != nil {
			return nil, err
		}
		if err := change(rec); err != nil {
			return nil, err
		}
		rec.SchemaVersion = installedSchema
		data, err := json.MarshalIndent(rec, "", "  ")
		if err != nil {
			return nil, err
		}
		return append(data, '\n'), nil
	})
}
