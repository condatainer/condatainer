package apptainer

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/toolpath"
	"github.com/condatainer/condatainer/internal/utils"
)

// unionSettings returns the settings file a launch of b through fuse-overlayfs starts from, or "" when b cannot make one.
//   - It is the file APPTAINER_CONFIG_FILE names, else the one b was built to read.
//   - A setuid install refuses a settings file of the user, and fuse-overlayfs must be one b finds.
func (b Bin) unionSettings() string {
	file, err := toolpath.Remember("settings", b.Path, b.settingsFile)
	if err != nil || file == "" {
		return ""
	}
	if _, err := toolpath.ResolveFor(b.Path, "fuse-overlayfs"); err != nil {
		return ""
	}
	if own := os.Getenv("APPTAINER_CONFIG_FILE"); own != "" {
		return own
	}
	return file
}

// settingsFile reads the path of b's settings file from its build configuration. It is "" for a setuid install.
func (b Bin) settingsFile() (string, error) {
	out, err := exec.Command(b.Path, "buildcfg").Output()
	if err != nil {
		return "", err
	}
	var file string
	for _, line := range strings.Split(string(out), "\n") {
		key, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		switch {
		case strings.HasSuffix(key, "_SUID_INSTALL") && value == "1":
			return "", nil
		case strings.HasSuffix(key, "_CONF_FILE"):
			file = value
		}
	}
	return file, nil
}

// overlaySetting matches the line that picks the overlay driver.
var overlaySetting = regexp.MustCompile(`(?m)^[ \t]*enable overlay[ \t]*=.*$`)

// writeUnionSettings copies the settings file at from with fuse-overlayfs as the only overlay driver.
// It returns the copy, which the caller removes.
func writeUnionSettings(from string) (string, error) {
	data, err := os.ReadFile(from)
	if err != nil {
		return "", fmt.Errorf("read apptainer's settings: %w", err)
	}
	text := overlaySetting.ReplaceAllString(string(data), "") + "\nenable overlay = driver\n"

	dir, err := config.EnsureTmpDir()
	if err != nil {
		return "", fmt.Errorf("write apptainer's settings: %w", err)
	}
	f, err := os.CreateTemp(dir, "cnt-apptainer-*.conf")
	if err != nil {
		return "", fmt.Errorf("write apptainer's settings: %w", err)
	}
	_, err = f.WriteString(text)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return "", fmt.Errorf("write apptainer's settings: %w", err)
	}
	return f.Name(), nil
}

var warnedUnion sync.Map

// warnUnion tells once per binary that it cannot mount a read-only .img through fuse-overlayfs, and what happens instead.
func warnUnion(path, instead string) {
	if _, seen := warnedUnion.LoadOrStore(path, true); seen {
		return
	}
	utils.PrintWarning("%s cannot hide what a read-only .img removed. %s", path, instead)
}
