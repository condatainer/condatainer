package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/condatainer/condatainer/internal/settings"
	"github.com/condatainer/condatainer/internal/utils"
	"go.yaml.in/yaml/v3"
)

// ConfigFilename is the name of the config file
const ConfigFilename = "config"

// ConfigType is the type of config file
const ConfigType = "yaml"

// configLayers holds the loaded config files in priority order (user, extra-root, cnt-root), and badFiles those that cannot be read.
var (
	configLayers []*Layer
	badFiles     []*BadFileError
	layersMu     sync.RWMutex
)

// loadedLayers returns the loaded config files. A reload replaces the slice, never edits it.
func loadedLayers() []*Layer {
	layersMu.RLock()
	defer layersMu.RUnlock()
	return configLayers
}

// GetConfigLayers returns the loaded config files in priority order.
func GetConfigLayers() []*Layer { return loadedLayers() }

// LoadLayers reads every existing config file and sets the defaults. A scalar key
// is won by the highest-priority layer that sets it; array keys merge across all
// layers, channels excepted.
//   - A file that cannot be read is left out, and the others still apply. BadFiles lists it.
func LoadLayers() {
	recordStamps()
	installLayers(readLayers())
}

// BadFiles returns the config files LoadLayers left out, in priority order.
func BadFiles() []*BadFileError {
	layersMu.RLock()
	defer layersMu.RUnlock()
	return badFiles
}

// readLayers reads every existing config file, in priority order, and splits off those that cannot be read.
func readLayers() (layers []*Layer, bad []*BadFileError) {
	for _, src := range GetConfigSearchPaths() {
		if !src.Exists {
			continue
		}
		layer, err := readLayer(src.Path, src.Type)
		var broken *BadFileError
		switch {
		case errors.As(err, &broken):
			bad = append(bad, broken)
		case err == nil:
			layers = append(layers, layer)
		}
	}
	return layers, bad
}

func installLayers(layers []*Layer, bad []*BadFileError) {
	feed := make([]settings.Layer, len(layers))
	for i, l := range layers {
		feed[i] = l
	}
	layersMu.Lock()
	configLayers, badFiles = layers, bad
	layersMu.Unlock()
	settings.SetLayers(feed)
}

// GetUserConfigPath returns the path to the user config file
func GetUserConfigPath() (string, error) {
	dir := GetUserConfigDir()
	if dir == "" {
		return "", errors.New("no home directory for the user config")
	}
	return filepath.Join(dir, ConfigFilename+"."+ConfigType), nil
}

// GetRootConfigPath returns the root config path (CNT_ROOT or standalone layout).
// Returns empty string if the root dir is not set.
func GetRootConfigPath() string {
	if rootDir := GetRootDir(); rootDir != "" {
		return filepath.Join(rootDir, ConfigFilename+"."+ConfigType)
	}
	return ""
}

// GetExtraRootConfigPath returns the extra-root config path ($CNT_EXTRA_ROOT/config.yaml).
// Returns empty string if CNT_EXTRA_ROOT is not set.
func GetExtraRootConfigPath() string {
	if extraRoot := GetExtraRootDir(); extraRoot != "" {
		return filepath.Join(extraRoot, ConfigFilename+"."+ConfigType)
	}
	return ""
}

// ConfigSearchPath represents a config file location with metadata
type ConfigSearchPath struct {
	Path   string // Full path to config file
	Type   string // Type: "user", "extra-root", "cnt-root"
	Exists bool   // Whether the file exists
	InUse  bool   // Whether this is the active config file
}

// fileExists checks if a path exists and is a regular file (not a directory)
func fileExists(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return info.Mode().IsRegular()
}

// GetLoadedConfigPaths returns the file paths of all config files actually loaded by
// LoadLayers, in priority order. These are the files that actively contribute to the
// effective configuration (via scalar precedence + array merging).
func GetLoadedConfigPaths() []string {
	paths := make([]string, 0, len(loadedLayers()))
	for _, l := range loadedLayers() {
		paths = append(paths, l.Path)
	}
	return paths
}

// GetConfigSearchPaths returns all config search paths in priority order.
//   - This matches the order used by LoadLayers.
//   - InUse is true for every config file that was loaded (all contribute via merging), not just the primary.
//   - Duplicate paths (e.g. CNT_EXTRA_ROOT == CNT_ROOT) are skipped.
func GetConfigSearchPaths() []ConfigSearchPath {
	// Build loaded-path set for InUse: all loaded layers contribute, not just primary.
	loadedPaths := make(map[string]bool)
	for _, p := range GetLoadedConfigPaths() {
		loadedPaths[p] = true
	}

	var paths []ConfigSearchPath
	seenPaths := make(map[string]bool)

	add := func(path, typ string) {
		if path == "" || seenPaths[path] {
			return
		}
		seenPaths[path] = true
		paths = append(paths, ConfigSearchPath{
			Path:   path,
			Type:   typ,
			Exists: fileExists(path),
			InUse:  loadedPaths[path],
		})
	}

	// Priority order matches LoadLayers: user > extra-root > cnt-root
	if userPath, err := GetUserConfigPath(); err == nil {
		add(userPath, "user")
	}
	if extraRoot := GetExtraRootDir(); extraRoot != "" {
		add(filepath.Join(extraRoot, ConfigFilename+"."+ConfigType), "extra-root")
	}
	if rootPath := GetRootConfigPath(); rootPath != "" {
		add(rootPath, "cnt-root")
	}

	return paths
}

// GetConfigPathByLayer returns the config path of a layer and the layer's full name.
func GetConfigPathByLayer(layer string) (path, layerType string, err error) {
	parsed, err := ParseDataLayer(layer)
	if err != nil {
		return "", "", err
	}
	switch parsed {
	case LayerCntRoot:
		if path = GetRootConfigPath(); path == "" {
			return "", "", fmt.Errorf("cnt-root dir not available (not a standalone layout and CNT_ROOT not set)")
		}
	case LayerExtraRoot:
		if path = GetExtraRootConfigPath(); path == "" {
			return "", "", fmt.Errorf("CNT_EXTRA_ROOT is not set")
		}
	default:
		if path, err = GetUserConfigPath(); err != nil {
			return "", "", err
		}
	}
	return path, string(parsed), nil
}

// ResolveWritableConfigPath determines where a config-mutating command should write.
//   - A non-empty layer is resolved and checked for writability.
//   - With no layer, the active config file is used when writable. Otherwise it falls back to the user config path, as `config init` does.
//   - A file that cannot be read is ErrBadConfigFile, never passed over for another layer.
//   - Writability is checked on the file itself, not just its directory. A read-only file in a writable directory, such as a frozen shared config, is not a valid target.
func ResolveWritableConfigPath(layer string) (path, layerType string, err error) {
	path, layerType, _, err = resolveWritableConfigPath(layer)
	return path, layerType, err
}

// ResolveWritableConfigPathVerbose is ResolveWritableConfigPath plus the layer it
// fell back from. fellBackFrom is empty unless an active config existed but was
// read-only, forcing the write down to the user layer — callers report that, since
// the change then applies only to the current user.
func ResolveWritableConfigPathVerbose(layer string) (path, layerType, fellBackFrom string, err error) {
	return resolveWritableConfigPath(layer)
}

func resolveWritableConfigPath(layer string) (path, layerType, fellBackFrom string, err error) {
	path, layerType, fellBackFrom, err = findWritableConfigPath(layer)
	if err == nil {
		err = CheckConfigFile(path)
	}
	return path, layerType, fellBackFrom, err
}

// ErrBadConfigFile reports a command that needs a config file that cannot be read. The reason is in BadFiles.
var ErrBadConfigFile = errors.New("cannot be used until it is fixed")

// CheckConfigFile returns ErrBadConfigFile when the config file at path exists and cannot be read.
func CheckConfigFile(path string) error {
	_, err := readLayer(path, "")
	if bad := (*BadFileError)(nil); errors.As(err, &bad) {
		return fmt.Errorf("%s %w", path, ErrBadConfigFile)
	}
	return nil
}

func findWritableConfigPath(layer string) (path, layerType, fellBackFrom string, err error) {
	if layer != "" {
		path, layerType, err = GetConfigPathByLayer(layer)
		if err != nil {
			return "", "", "", err
		}
		if !utils.CanWriteToFile(path) {
			return "", "", "", fmt.Errorf(
				"config layer '%s' is read-only: %s\nuse a different layer or run with appropriate permissions",
				layerType, path,
			)
		}
		return path, layerType, "", nil
	}

	// Auto-detect: the first existing config file when writable, else user config
	for _, active := range GetConfigSearchPaths() {
		if !active.Exists {
			continue
		}
		if utils.CanWriteToFile(active.Path) {
			return active.Path, active.Type, "", nil
		}
		fellBackFrom = active.Type
		break
	}
	path, err = GetUserConfigPath()
	if err != nil {
		return "", "", "", fmt.Errorf("failed to determine user config path: %w", err)
	}
	if fellBackFrom == "user" {
		// The user's own config is unwritable; falling back to itself would loop.
		return "", "", "", fmt.Errorf(
			"user config is read-only: %s\nfix its permissions to change settings", path,
		)
	}
	return path, "user", fellBackFrom, nil
}

// ResolveReadableConfigPath resolves a config layer name to a config file path for reading.
// Unlike ResolveWritableConfigPath it does not check write permissions.
func ResolveReadableConfigPath(layer string) (path, layerType string, err error) {
	if layer == "" {
		path, err = GetUserConfigPath()
		if err != nil {
			return "", "", fmt.Errorf("failed to determine user config path: %w", err)
		}
		return path, "user", nil
	}
	return GetConfigPathByLayer(layer)
}

// ReadConfigSliceKey reads a string-slice key from a config file.
// Returns nil if the file doesn't exist or the key is not set.
func ReadConfigSliceKey(configPath, key string) []string {
	if configPath == "" {
		return nil
	}
	l, err := readLayer(configPath, "")
	if err != nil {
		return nil
	}
	return l.GetStringSlice(key)
}

// HiddenList is the list that a list key set in layer for the first time would take out of effect, and the layer it comes from or "default".
//   - A replaced list hides the nearest lower layer that sets it, else the default.
//   - A merged list hides only the default, and only while no layer sets the key.
func HiddenList(k *settings.Key, layer string) (list []string, from string) {
	setIn := func(l *Layer) bool { return l.InConfig(k.Name) }
	if k.MergesLayers() {
		if slices.ContainsFunc(GetConfigLayers(), setIn) {
			return nil, ""
		}
	} else if lower := lowerLayers(layer); slices.ContainsFunc(lower, setIn) {
		l := lower[slices.IndexFunc(lower, setIn)]
		return l.GetStringSlice(k.Name), l.Type
	}
	return slices.Clone(k.DefaultList), "default"
}

// UpdateConfigKey sets key to value in the config file at path, creating the directory and file if needed.
func UpdateConfigKey(path, key string, value any) error {
	return editLayerFile(path, func(root *yaml.Node) error { return setKey(root, key, value) })
}

// ReadConfigAllKeys returns all keys explicitly set in the config file at path.
func ReadConfigAllKeys(path string) []string {
	l, err := readLayer(path, "")
	if err != nil {
		return nil
	}
	return l.Keys()
}

// ReadConfigKey reads a single key from a config file.
// Returns "" if the file doesn't exist, can't be read, or the key is not set.
func ReadConfigKey(configPath, key string) string {
	if configPath == "" {
		return ""
	}
	l, err := readLayer(configPath, "")
	if err != nil {
		return ""
	}
	return l.GetString(key)
}

// AddMissing sets the keys of values that neither the config file at path nor a layer below it sets, and returns them sorted.
//   - The file is created if needed, even with nothing to add. Its other settings stay.
func AddMissing(path, layer string, values map[string]string) (added []string, err error) {
	for key := range values {
		if !slices.ContainsFunc(lowerLayers(layer), func(l *Layer) bool { return l.InConfig(key) }) {
			added = append(added, key)
		}
	}
	slices.Sort(added)
	err = editLayerFile(path, func(root *yaml.Node) error {
		file := &Layer{root: root}
		added = slices.DeleteFunc(added, file.InConfig)
		for _, key := range added {
			if err := setKey(root, key, values[key]); err != nil {
				return err
			}
		}
		return nil
	})
	return added, err
}

// lowerLayers returns the loaded config files below layer, highest first.
func lowerLayers(layer string) []*Layer {
	order := []string{"user", "extra-root", "cnt-root"}
	return slices.DeleteFunc(slices.Clone(GetConfigLayers()), func(l *Layer) bool {
		return slices.Index(order, l.Type) <= slices.Index(order, layer)
	})
}

// SetConfigKey sets a single key in the config file at path, creating it if needed.
//   - Existing keys are preserved.
//   - No-op if the file already has the key set to the same value.
func SetConfigKey(path, key, value string) error {
	if l, err := readLayer(path, ""); err == nil && l.GetString(key) == value {
		return nil
	}
	return UpdateConfigKey(path, key, value)
}

// RenameConfigKey moves the value of old to new in the config file at path, converting it with migrate when it is not nil.
//   - A key renamed within its own section is renamed where it stands, so order and comments stay.
//   - When new is already set the old value is dropped, since the new key wins.
//   - With keep, the old key stays and new gets a copy of the value, so a version that only knows the old name still reads it.
func RenameConfigKey(path, old, new string, migrate func(string) (string, error), keep bool) error {
	return editLayerFile(path, func(root *yaml.Node) error {
		node := lookup(root, splitKey(old))
		if node == nil {
			return nil
		}
		if lookup(root, splitKey(new)) != nil {
			if !keep {
				deleteKey(root, splitKey(old))
			}
			return nil
		}
		if keep {
			copied := *node
			if migrate != nil && copied.Kind == yaml.ScalarNode {
				migrated, err := migrate(copied.Value)
				if err != nil {
					return fmt.Errorf("%s: %w", old, err)
				}
				if migrated != copied.Value {
					n, err := newValueNode(migrated)
					if err != nil {
						return err
					}
					n.LineComment = copied.LineComment
					copied = *n
				}
			}
			return setKeyNode(root, new, &copied)
		}
		if migrate != nil && node.Kind == yaml.ScalarNode {
			migrated, err := migrate(node.Value)
			if err != nil {
				return fmt.Errorf("%s: %w", old, err)
			}
			if migrated != node.Value {
				n, err := newValueNode(migrated)
				if err != nil {
					return err
				}
				n.LineComment = node.LineComment
				*node = *n
			}
		}
		if renameInPlace(root, splitKey(old), splitKey(new)) {
			return nil
		}
		keep := *node
		deleteKey(root, splitKey(old))
		return setKeyNode(root, new, &keep)
	})
}

// renameInPlace renames the last segment of a nested key whose section does not change.
func renameInPlace(root *yaml.Node, oldParts, newParts []string) bool {
	if len(oldParts) != len(newParts) || len(oldParts) == 0 {
		return false
	}
	m := root
	for i, p := range oldParts[:len(oldParts)-1] {
		if p != newParts[i] {
			return false
		}
		idx := childIndex(m, p)
		if idx < 0 || deref(m.Content[idx]).Kind != yaml.MappingNode {
			return false
		}
		m = deref(m.Content[idx])
	}
	idx := childIndex(m, oldParts[len(oldParts)-1])
	if idx < 0 {
		return false
	}
	m.Content[idx-1].Value = newParts[len(newParts)-1]
	return true
}

// DeleteConfigKey removes a key from the config file at path, and any parent mapping it leaves empty.
// A missing file is not an error.
func DeleteConfigKey(path, key string) error {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil
	}
	return editLayerFile(path, func(root *yaml.Node) error {
		deleteKey(root, splitKey(key))
		return nil
	})
}

// LoadSources resolves the sources from the loaded layers.
func LoadSources() {
	// Recipe collections, in order; earlier entries shadow later ones.
	Global.Sources = layerSources()
}
