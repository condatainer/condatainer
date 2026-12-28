package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/utils"
)

// ApplyHomeOverride replaces HOME with home_override, once, after the config layers load.
//   - An unset $VAR in the value, a relative path, or a directory that cannot be created, warns and leaves HOME alone.
//   - Job scripts replace HOME the same way (scheduler.JobHome).
//   - The data search paths and build.logs_dir follow the new HOME; build.logs_dir unless it is configured.
func ApplyHomeOverride() {
	dir, err := HomeOverrideDir()
	if dir == "" && err == nil {
		return
	}
	if err == nil {
		err = utils.MkdirAllShared(dir)
	}
	if err != nil {
		utils.PrintWarning("home_override ignored: %v", err)
		return
	}
	utils.ReplaceHome(dir)
	scheduler.JobHome = dir
	GlobalDataPaths = DataPaths{} // search paths are rebuilt against the new HOME
}

// HomeOverrideDir returns the absolute home_override directory, or "" when it is not set.
// An unset $VAR in the value, or a relative path, is an error.
func HomeOverrideDir() (string, error) {
	if HomeOverride() == "" {
		return "", nil
	}
	return resolveHomeOverride(HomeOverride())
}

// resolveHomeOverride expands the environment in raw and returns an absolute path.
//   - $HOME and a leading ~ are the user's own home, since a job starts with HOME already replaced.
//   - A variable that is unset or empty is an error, so $SCRATCH/x never becomes /x. So is a relative path.
func resolveHomeOverride(raw string) (string, error) {
	if raw == "~" || strings.HasPrefix(raw, "~/") {
		raw = "$HOME" + raw[1:]
	}
	var unset []string
	dir := os.Expand(raw, func(name string) string {
		v := os.Getenv(name)
		if name == "HOME" {
			v, _ = utils.RealHome()
		}
		if v == "" {
			unset = append(unset, "$"+name)
		}
		return v
	})
	if len(unset) > 0 {
		return "", fmt.Errorf("%s is not set", strings.Join(unset, ", "))
	}
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("%q is not an absolute path", dir)
	}
	return filepath.Clean(dir), nil
}

// validateHomeOverride refuses a value that is a relative path whatever its variables hold.
func validateHomeOverride(text string) error {
	if text == "" || text == "~" || strings.HasPrefix(text, "~/") || strings.HasPrefix(text, "/") || strings.HasPrefix(text, "$") {
		return nil
	}
	return fmt.Errorf("%q is not an absolute path", text)
}
