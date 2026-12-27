package helper

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/helper/helperscript"
	"github.com/condatainer/condatainer/internal/runtime/mount"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
)

// HelperConfigPath returns the path to the per-helper saved config file.
// Path: ~/.config/condatainer/helper-config/{name}.conf
func HelperConfigPath(name string) string {
	configDir := config.GetUserConfigDir()
	if configDir == "" {
		return ""
	}
	return filepath.Join(configDir, "helper-config", name+".conf")
}

func helperConfigPath(name string) string { return HelperConfigPath(name) }

// GetHelperConfigKey reads a single key from the per-helper config, in its exact case.
//   - Returns ("", false) if the file or key is absent.
func GetHelperConfigKey(name, key string) (string, bool) {
	cfg, err := LoadHelperConfig(name)
	if err != nil {
		return "", false
	}
	v, ok := cfg[key]
	return v, ok
}

// SetHelperConfigKey updates or inserts a single key in the per-helper config, preserving all other existing keys.
//   - The key is kept in its exact case, and the value as NormalizeConfigValue writes it.
func SetHelperConfigKey(name, key, value string) error {
	value, err := NormalizeConfigValue(key, value)
	if err != nil {
		return err
	}
	_, err = UpdateHelperConfig(name, func(cfg map[string]string) error {
		cfg[key] = value
		return nil
	})
	return err
}

// RemoveHelperConfigKey deletes key from the per-helper config and keeps the others.
//   - It reports false, and writes nothing, when the key is not saved.
//   - Any saved key goes, also one the helper does not declare.
func RemoveHelperConfigKey(name, key string) (bool, error) {
	cfg, err := LoadHelperConfig(name)
	if err != nil {
		return false, err
	}
	if _, ok := cfg[key]; !ok {
		return false, nil
	}
	found := false
	_, err = UpdateHelperConfig(name, func(cfg map[string]string) error {
		_, found = cfg[key]
		delete(cfg, key)
		return nil
	})
	return found && err == nil, err
}

// NotFound is the refusal of a helper that is not installed.
func NotFound(name string) error {
	return fmt.Errorf("helper %s not found", name)
}

// NormalizeConfigValue is the form a saved value is stored in.
//   - mem and time are read as a person types them and stored with their unit, "16G" or "1h30m", so a stored value never depends on what a bare number means.
//   - cpu is a whole number above 0, and gpu is what --gpu takes.
//   - Any other key is stored as given.
func NormalizeConfigValue(key, value string) (string, error) {
	switch key {
	case "cpu":
		n, err := strconv.Atoi(value)
		if err != nil || n <= 0 {
			return "", fmt.Errorf("cpu: %q is not a whole number above 0", value)
		}
		return strconv.Itoa(n), nil
	case "gpu":
		if _, err := scheduler.ParseGPU(value); err != nil {
			return "", fmt.Errorf("gpu: %q is not a GPU request: use 1, a100 or a100:2", value)
		}
	case "mem":
		mb, err := units.ParseSizeInput(value)
		if err != nil || mb == 0 {
			return "", fmt.Errorf("mem: %q is not a size: use 16 (GiB), 1.5G or 512M", value)
		}
		return units.FormatSizeInput(mb), nil
	case "time":
		d, err := units.ParseTimeInput(value)
		if err != nil || d == 0 {
			return "", fmt.Errorf("time: %q is not a time: use 12 (hours), 12:30 or 2h30m", value)
		}
		return units.FormatDuration(d), nil
	}
	return value, nil
}

// ConfigKeys are the run settings a helper's saved config holds besides its slots and parameters.
var ConfigKeys = []string{"cpu", "mem", "time", "gpu", "account", "partition"}

// SlotConfigKey is the saved-config key of a slot's choice: slot.NAME.
func SlotConfigKey(name string) string { return "slot." + name }

// ParamConfigKey is the saved-config key of a parameter's value: param.NAME.
func ParamConfigKey(name string) string { return "param." + name }

// CheckConfigKey refuses a key and value a helper's saved config does not take.
//   - A key is a run setting of ConfigKeys, slot.NAME or param.NAME, in its exact case, so a mistyped key is never saved.
//   - slot.NAME and param.NAME name a slot or a parameter h declares.
//   - A slot's value is checked as checkSlotConfig does, and a parameter's against its values=.
func CheckConfigKey(h helperscript.Header, key, value string) error {
	if slices.Contains(ConfigKeys, key) {
		return nil
	}
	if name, ok := strings.CutPrefix(key, "param."); ok {
		for _, p := range h.Params {
			if p.Name != name {
				continue
			}
			if len(p.Values) > 0 && !slices.Contains(p.Values, value) {
				return fmt.Errorf("%s: %s is not one of %s", key, value, strings.Join(p.Values, ", "))
			}
			return nil
		}
		return fmt.Errorf("%s: the helper declares no parameter %q", key, name)
	}
	if strings.HasPrefix(key, "slot.") {
		return checkSlotConfig(h.Slots, key, value)
	}
	return fmt.Errorf("%q is not a saved setting: use %s, slot.NAME or param.NAME", key, strings.Join(ConfigKeys, ", "))
}

// checkSlotConfig refuses a saved slot choice the helper does not take.
//   - The slot must be declared.
//   - A closed choices= takes a choice by its full or short name. An open one, or a slot with none, takes any value its range admits.
//   - A slot with a line per distro is checked against the line decls holds, so the caller picks it with mount.ForDistro.
func checkSlotConfig(decls []mount.Decl, key, value string) error {
	name, _ := strings.CutPrefix(key, "slot.")
	for _, d := range decls {
		if d.Name != name {
			continue
		}
		if _, short := d.Aliases[value]; !d.Missing && (short || len(d.Choices) > 0 && d.Takes(d.Under(value))) {
			return nil
		}
		if !d.Missing && (d.Open || len(d.Choices) == 0) {
			return d.CheckValue(d.Under(value))
		}
		return mount.Binding{Decl: d, Requested: value}.Refusal()
	}
	return fmt.Errorf("%s: the helper declares no slot %q", key, name)
}

// WithSavedSlots adds a saved choice for each slot the values do not bind, as NAME=OVERLAY, so a saved choice stands below --slot and a reused run.
func WithSavedSlots(decls []mount.Decl, saved map[string]string, values []string) []string {
	bound := map[string]bool{}
	for _, v := range values {
		name, _, _ := strings.Cut(v, "=")
		bound[strings.TrimSpace(name)] = true
	}
	for _, d := range decls {
		if v := saved[SlotConfigKey(d.Name)]; v != "" && !bound[d.Name] {
			values = append(values, d.Name+"="+v)
			bound[d.Name] = true
		}
	}
	return values
}

// ApplySavedDefaults fills what opts leaves empty from the helper's saved config, and returns the saved keys it used.
//   - cpu, mem, time and gpu fill opts.Resources, and account and partition fill opts.Account and opts.Partition. A value that does not parse is skipped.
//   - param.NAME fills a parameter opts.Params does not hold, when the value is not empty.
//   - slot.NAME fills a slot opts.Slots does not bind, as WithSavedSlots does.
func ApplySavedDefaults(h helperscript.Header, saved map[string]string, opts *RunOptions) []string {
	var used []string
	fill := func(key string) { used = append(used, key) }
	res := opts.Resources
	if res == nil {
		res = &scheduler.ResourceSpec{}
	}
	if v := saved["cpu"]; v != "" && res.CpusPerTask == 0 {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			res.CpusPerTask = n
			fill("cpu")
		}
	}
	if v := saved["mem"]; v != "" && res.GetMemPerNodeMB() == 0 {
		if mb, err := units.ParseSizeInput(v); err == nil && mb > 0 {
			res.MemPerNodeMB = mb
			fill("mem")
		}
	}
	if v := saved["time"]; v != "" && res.Time == 0 {
		if d, err := units.ParseTimeInput(v); err == nil && d > 0 {
			res.Time = d
			fill("time")
		}
	}
	if v := saved["gpu"]; v != "" && v != "(none)" && res.Gpu == nil {
		if gpu, err := scheduler.ParseGPU(v); err == nil {
			res.Gpu = gpu
			fill("gpu")
		}
	}
	if res.CpusPerTask != 0 || res.GetMemPerNodeMB() != 0 || res.Time != 0 || res.Gpu != nil {
		opts.Resources = res
	}
	if v := saved["account"]; v != "" && opts.Account == "" {
		opts.Account = v
		fill("account")
	}
	if v := saved["partition"]; v != "" && opts.Partition == "" {
		opts.Partition = v
		fill("partition")
	}
	for _, p := range h.Params {
		v := saved[ParamConfigKey(p.Name)]
		if _, given := opts.Params[p.Name]; v == "" || given {
			continue
		}
		if opts.Params == nil {
			opts.Params = map[string]string{}
		}
		opts.Params[p.Name] = v
		fill(ParamConfigKey(p.Name))
	}
	before := len(opts.Slots)
	opts.Slots = WithSavedSlots(h.Slots, saved, opts.Slots)
	for _, v := range opts.Slots[before:] {
		name, _, _ := strings.Cut(v, "=")
		fill(SlotConfigKey(name))
	}
	return used
}

// LoadHelperConfig reads the saved KEY=value config for a helper.
// Returns an empty map if the file doesn't exist.
func LoadHelperConfig(name string) (map[string]string, error) {
	path := helperConfigPath(name)
	if path == "" {
		return map[string]string{}, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]string{}, nil
		}
		return nil, fmt.Errorf("opening helper config: %w", err)
	}
	return parseHelperConfig(data), nil
}

// parseHelperConfig reads KEY=value lines, and skips comments and blank lines.
func parseHelperConfig(data []byte) map[string]string {
	cfg := make(map[string]string)
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, _ := strings.Cut(line, "=")
		if k != "" {
			cfg[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return cfg
}

// UpdateHelperConfig applies change to a helper's saved config and returns the result.
//   - The settings are written as KEY=value lines, sorted by key.
//   - An error from change writes nothing.
func UpdateHelperConfig(name string, change func(cfg map[string]string) error) (map[string]string, error) {
	path := helperConfigPath(name)
	if path == "" {
		return nil, fmt.Errorf("cannot determine helper config path")
	}
	if err := utils.MkdirAllShared(filepath.Dir(path)); err != nil {
		return nil, err
	}
	var cfg map[string]string
	err := utils.UpdateFile(path, utils.PermFile, func(old []byte) ([]byte, error) {
		cfg = parseHelperConfig(old)
		if err := change(cfg); err != nil {
			return nil, err
		}
		var out strings.Builder
		for _, k := range slices.Sorted(maps.Keys(cfg)) {
			fmt.Fprintf(&out, "%s=%s\n", k, cfg[k])
		}
		return []byte(out.String()), nil
	})
	return cfg, err
}
