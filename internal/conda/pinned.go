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

func AddPin(path, spec string) error {
	name, err := matchSpecPackage(spec)
	if err != nil {
		return err
	}
	return updatePins(path, func(pins []string) ([]string, error) {
		return append(withoutPin(pins, name), strings.TrimSpace(spec)), nil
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
	return updatePins(path, func(pins []string) ([]string, error) {
		updated := withoutPin(pins, name)
		if len(updated) == len(pins) {
			return nil, fmt.Errorf("package %q is not pinned", name)
		}
		return updated, nil
	})
}

// withoutPin returns pins without those of the package name.
func withoutPin(pins []string, name string) []string {
	return slices.DeleteFunc(slices.Clone(pins), func(pin string) bool {
		pinName, err := matchSpecPackage(pin)
		return err == nil && pinName == name
	})
}

// updatePins applies change to the pins in the file at path.
func updatePins(path string, change func([]string) ([]string, error)) error {
	if err := utils.MkdirAllShared(filepath.Dir(path)); err != nil {
		return err
	}
	return utils.UpdateFile(path, utils.PermFile, func(old []byte) ([]byte, error) {
		pins, err := change(parsePins(old))
		if err != nil || len(pins) == 0 {
			return nil, err
		}
		return []byte(strings.Join(pins, "\n") + "\n"), nil
	})
}
