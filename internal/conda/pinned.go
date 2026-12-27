package conda

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/utils"
)

var matchSpecName = regexp.MustCompile(`^(?:[^[:space:]]+::)?([A-Za-z0-9_.-]+)`)

// matchSpecPackage returns the package name of a MatchSpec, without a channel before it: samtools for bioconda::samtools=1.21.
func matchSpecPackage(spec string) (string, error) {
	m := matchSpecName.FindStringSubmatch(strings.TrimSpace(spec))
	if len(m) != 2 {
		return "", fmt.Errorf("invalid package %q", spec)
	}
	return m[1], nil
}

func ReadPins(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parsePins(data), nil
}

// parsePins returns the pins in data, without comments and blank lines.
func parsePins(data []byte) []string {
	var pins []string
	for line := range strings.Lines(string(data)) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			pins = append(pins, line)
		}
	}
	return pins
}

// AddPin adds spec to the file at path, in place of the pin its package has.
func AddPin(path, spec string) error {
	name, err := matchSpecPackage(spec)
	if err != nil {
		return err
	}
	spec = strings.TrimSpace(spec)
	return updatePins(path, func(lines []string) ([]string, error) {
		at := slices.IndexFunc(lines, func(line string) bool { return pins(line, name) })
		if at < 0 {
			return append(lines, spec), nil
		}
		return slices.Insert(withoutPin(lines, name), at, spec), nil
	})
}

// ResolvePin converts a bare package name to an exact installed-version pin.
// An explicit MatchSpec is returned unchanged.
func (e *Environment) ResolvePin(ctx context.Context, spec string) (string, error) {
	name, err := matchSpecPackage(spec)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(spec) != name {
		return strings.TrimSpace(spec), nil
	}
	version, err := e.InstalledVersion(ctx, name)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s ==%s", name, version), nil
}

func (e *Environment) Pin(ctx context.Context, spec string) (string, error) {
	resolved, err := e.ResolvePin(ctx, spec)
	if err != nil {
		return "", err
	}
	return resolved, AddPin(e.PinnedPath, resolved)
}

func (e *Environment) Unpin(packageName string) error {
	return RemovePin(e.PinnedPath, packageName)
}

func RemovePin(path, packageName string) error {
	name, err := matchSpecPackage(packageName)
	if err != nil {
		return err
	}
	return updatePins(path, func(lines []string) ([]string, error) {
		updated := withoutPin(lines, name)
		if len(updated) == len(lines) {
			return nil, fmt.Errorf("package %q is not pinned", name)
		}
		return updated, nil
	})
}

// pins reports whether a line of a pinned file pins the package name. A comment pins nothing.
func pins(line, name string) bool {
	pinned, err := matchSpecPackage(line)
	return err == nil && pinned == name
}

// withoutPin returns lines without the pins of the package name.
func withoutPin(lines []string, name string) []string {
	return slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return pins(line, name) })
}

// updatePins applies change to the lines of the file at path, comments and blank lines included.
func updatePins(path string, change func([]string) ([]string, error)) error {
	if err := utils.MkdirAllShared(filepath.Dir(path)); err != nil {
		return err
	}
	return utils.UpdateFile(path, utils.PermFile, func(old []byte) ([]byte, error) {
		var lines []string
		for line := range strings.Lines(string(old)) {
			lines = append(lines, strings.TrimRight(line, "\r\n"))
		}
		lines, err := change(lines)
		if err != nil || len(lines) == 0 {
			return nil, err
		}
		return []byte(strings.Join(lines, "\n") + "\n"), nil
	})
}
