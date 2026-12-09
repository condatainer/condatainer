package cmd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
	"golang.org/x/mod/semver"
)

var selfUpdateCmd = &cobra.Command{
	Use:   "self-update",
	Short: "Update condatainer to the latest version",
	Long: `Download the latest condatainer from GitHub and replace the current binary.

- The replaced binary is kept as a hidden .prev beside it.
- Set GITHUB_TOKEN for a higher GitHub request limit.`,
	Example: `  condatainer self-update        # Update to the latest stable version
  condatainer self-update --yes
  condatainer self-update -f`,
	Args:         cobra.NoArgs,
	SilenceUsage: true,
	RunE:         runSelfUpdate,
}

var (
	selfUpdateForce bool
	selfUpdateDev   bool
)

func init() {
	rootCmd.AddCommand(selfUpdateCmd)
	selfUpdateCmd.Flags().BoolVarP(&selfUpdateForce, "force", "f", false, "Force update even if already on latest version")
	selfUpdateCmd.Flags().BoolVar(&selfUpdateDev, "dev", false, "Include pre-release versions")
}

// authorizeGitHub sends GITHUB_TOKEN, when it is set, with a request to the GitHub API and to no other host.
func authorizeGitHub(req *http.Request) {
	if token := os.Getenv("GITHUB_TOKEN"); token != "" && req.URL.Host == "api.github.com" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
}

func runSelfUpdate(cmd *cobra.Command, args []string) error {
	// Get current executable path
	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("failed to get executable path: %w", err)
	}

	// Resolve symlinks
	exePath, err = filepath.EvalSymlinks(exePath)
	if err != nil {
		return fmt.Errorf("failed to resolve symlink: %w", err)
	}
	if binDir := filepath.Dir(exePath); !utils.CanWriteToDir(binDir) {
		return fmt.Errorf("%s is not writable", binDir)
	}

	// Detect OS and architecture
	osName := runtime.GOOS
	arch := runtime.GOARCH

	if selfUpdateDev {
		utils.PrintNote("Dev mode enabled, including pre-release versions")
	}

	utils.PrintMessage("Fetching latest release information...")

	// Get release from GitHub API
	var releaseURL string
	if selfUpdateDev {
		// Fetch all releases to find the latest (including pre-releases)
		releaseURL = fmt.Sprintf("https://api.github.com/repos/%s/releases", config.GitHubRepo)
	} else {
		// Fetch only the latest stable release
		releaseURL = fmt.Sprintf("https://api.github.com/repos/%s/releases/latest", config.GitHubRepo)
	}

	req, err := http.NewRequestWithContext(cmd.Context(), http.MethodGet, releaseURL, nil)
	if err != nil {
		return fmt.Errorf("failed to fetch release information: %w", err)
	}
	authorizeGitHub(req)
	resp, err := (&http.Client{Timeout: time.Minute}).Do(req)
	if err != nil {
		return fmt.Errorf("failed to fetch release information: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("failed to fetch release: HTTP %d", resp.StatusCode)
		if resp.StatusCode == http.StatusForbidden && resp.Header.Get("X-RateLimit-Remaining") == "0" {
			err = fmt.Errorf("%w, the request limit is used up", err)
			if os.Getenv("GITHUB_TOKEN") == "" {
				err = fmt.Errorf("%w; set GITHUB_TOKEN for a higher limit", err)
			}
		}
		return err
	}

	type releaseAsset struct {
		Name               string `json:"name"`
		Size               int64  `json:"size"`
		BrowserDownloadURL string `json:"browser_download_url"`
	}

	type releaseInfo struct {
		TagName    string         `json:"tag_name"`
		Prerelease bool           `json:"prerelease"`
		Assets     []releaseAsset `json:"assets"`
	}

	var release releaseInfo

	if selfUpdateDev {
		// Parse array of releases and find the latest
		var releases []releaseInfo
		if err := json.NewDecoder(resp.Body).Decode(&releases); err != nil {
			return fmt.Errorf("failed to parse release information: %w", err)
		}

		if len(releases) == 0 {
			return fmt.Errorf("no releases found")
		}

		// The releases are already sorted by creation date (newest first)
		// Take the first one (latest release, stable or pre-release)
		release = releases[0]
	} else {
		// Parse single latest stable release
		if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
			return fmt.Errorf("failed to parse release information: %w", err)
		}
	}

	// Check if already on latest version
	currentVersion := "v" + config.Version
	latestVersion := strings.TrimSpace(release.TagName)

	// Compare versions semantically; if parsing fails we assume the
	// latest version is newer (so we update).
	cmp := compareVersions(currentVersion, latestVersion)

	if cmp >= 0 && !selfUpdateForce {
		// Current version >= latest version (equal or newer)
		if cmp == 0 {
			utils.PrintSuccess("Already on the latest version %s!", latestVersion)
		} else {
			utils.PrintSuccess("Already on a newer version %s (latest: %s)",
				currentVersion, latestVersion)
		}
		return nil
	}

	utils.PrintMessage("Current version: %s", currentVersion)
	if release.Prerelease {
		utils.PrintMessage("Latest pre-release: %s", latestVersion)
	} else {
		utils.PrintMessage("Latest version: %s", latestVersion)
	}

	// Ask for confirmation unless global --yes flag or --force flag is provided
	if !utils.ShouldAnswerYes() && !selfUpdateForce {
		if !utils.Confirm(cmd.Context(), os.Stdout, "Update to the latest version? [y/N]: ") {
			return nil
		}
	}

	// Find matching binary for current OS/arch
	// Expected format: condatainer_{os}_{arch} (e.g., condatainer_linux_amd64)
	binaryName := fmt.Sprintf("condatainer_%s_%s", osName, arch)
	var asset *releaseAsset
	for i := range release.Assets {
		if release.Assets[i].Name == binaryName {
			asset = &release.Assets[i]
			break
		}
	}

	if asset == nil {
		return fmt.Errorf("no binary found for %s/%s in release %s", osName, arch, release.TagName)
	}

	utils.PrintMessage("Downloading condatainer %s for %s/%s...", release.TagName, osName, arch)

	tempPath := filepath.Join(filepath.Dir(exePath), fmt.Sprintf(".%s.tmp.%d", filepath.Base(exePath), os.Getpid()))
	if err := utils.DownloadExecutable(cmd.Context(), asset.BrowserDownloadURL, tempPath); err != nil {
		os.Remove(tempPath)
		return fmt.Errorf("failed to download latest version: %w", err)
	}
	if info, err := os.Stat(tempPath); err != nil || info.Size() != asset.Size {
		os.Remove(tempPath)
		return fmt.Errorf("the downloaded binary is incomplete; run the update again")
	}

	keepPrevious(exePath)
	if err := os.Rename(tempPath, exePath); err != nil {
		os.Remove(tempPath)
		return fmt.Errorf("failed to replace executable: %w", err)
	}

	utils.PrintSuccess("CondaTainer updated to %s!", release.TagName)

	return nil
}

// keepPrevious hardlinks exePath to a hidden .prev beside it, so a process
// still running the old binary on another node keeps a file to read. Best
// effort: a filesystem without hardlinks updates without one.
func keepPrevious(exePath string) {
	prev := filepath.Join(filepath.Dir(exePath), "."+filepath.Base(exePath)+".prev")
	os.Remove(prev) //nolint:errcheck
	if err := os.Link(exePath, prev); err != nil {
		utils.PrintDebug("not keeping the previous binary: %v", err)
	}
}

// compareVersions compares two semantic versions: -1 if v1 < v2, 0 if equal, 1 if v1 > v2.
//   - Pre-releases follow semver ("1.2.3-alpha" < "1.2.3").
//   - Build metadata is only a secondary lexicographic tie-breaker.
func compareVersions(v1, v2 string) int {
	// semver package requires a leading 'v'; add it if missing so that
	// canonicalization succeeds for numeric-only tags.
	if !strings.HasPrefix(v1, "v") {
		v1 = "v" + v1
	}
	if !strings.HasPrefix(v2, "v") {
		v2 = "v" + v2
	}
	c1 := semver.Canonical(v1)
	c2 := semver.Canonical(v2)
	if c1 == "" || c2 == "" {
		// If we can't parse a version, assume the first is older so an update
		// will be attempted.
		return -1
	}
	res := semver.Compare(c1, c2)
	if res != 0 {
		return res
	}
	b1 := semver.Build(v1)
	b2 := semver.Build(v2)
	if b1 != b2 {
		if b1 < b2 {
			return -1
		}
		return 1
	}
	return 0
}
