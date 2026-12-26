package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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
  condatainer self-update --dev  # Or to a newer pre-release
  condatainer self-update -f     # Without asking`,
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
	selfUpdateCmd.Flags().BoolVarP(&selfUpdateForce, "force", "f", false, "Do not ask, and replace the same or a newer version too")
	selfUpdateCmd.Flags().BoolVar(&selfUpdateDev, "dev", false, "Include pre-releases")
}

// authorizeGitHub sends GITHUB_TOKEN, when it is set, with a request to the GitHub API and to no other host.
func authorizeGitHub(req *http.Request) {
	if token := os.Getenv("GITHUB_TOKEN"); token != "" && req.URL.Host == "api.github.com" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
}

// githubReleases is where the releases are described, replaceable by tests.
var githubReleases = "https://api.github.com/repos/" + config.GitHubRepo + "/releases"

var errNoRelease = errors.New("no release found")

// selfRelease is the part of a GitHub release that an update reads.
type selfRelease struct {
	TagName    string             `json:"tag_name"`
	Draft      bool               `json:"draft"`
	Prerelease bool               `json:"prerelease"`
	Assets     []selfReleaseAsset `json:"assets"`
}

type selfReleaseAsset struct {
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

// binary is the asset for this system, named condatainer_<os>_<arch>.
func (r selfRelease) binary() (selfReleaseAsset, error) {
	name := fmt.Sprintf("condatainer_%s_%s", runtime.GOOS, runtime.GOARCH)
	for _, a := range r.Assets {
		if a.Name == name {
			return a, nil
		}
	}
	return selfReleaseAsset{}, fmt.Errorf("release %s has no binary for %s/%s", r.TagName, runtime.GOOS, runtime.GOARCH)
}

// newestRelease finds the latest stable release, or with dev the highest version of all, pre-releases included.
func newestRelease(ctx context.Context, dev bool) (selfRelease, error) {
	if !dev {
		var latest selfRelease
		err := getRelease(ctx, githubReleases+"/latest", &latest)
		return latest, err
	}
	var all []selfRelease
	if err := getRelease(ctx, githubReleases+"?per_page=100", &all); err != nil {
		return selfRelease{}, err
	}
	all = slices.DeleteFunc(all, func(r selfRelease) bool { return r.Draft || !semver.IsValid(r.TagName) })
	if len(all) == 0 {
		return selfRelease{}, errNoRelease
	}
	return slices.MaxFunc(all, func(a, b selfRelease) int { return compareVersions(a.TagName, b.TagName) }), nil
}

// getRelease reads the JSON at address into out.
func getRelease(ctx context.Context, address string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	authorizeGitHub(req)
	resp, err := (&http.Client{Timeout: time.Minute}).Do(req)
	if err != nil {
		if bad := (*url.Error)(nil); errors.As(err, &bad) {
			err = bad.Err // the message says what was read, so the request is left out
		}
		return fmt.Errorf("cannot look up the releases on GitHub: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("cannot look up the releases on GitHub: HTTP %d", resp.StatusCode)
		if resp.StatusCode == http.StatusForbidden && resp.Header.Get("X-RateLimit-Remaining") == "0" {
			err = fmt.Errorf("%w, the request limit is used up", err)
			if os.Getenv("GITHUB_TOKEN") == "" {
				err = fmt.Errorf("%w; set GITHUB_TOKEN for a higher limit", err)
			}
		}
		return err
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("cannot read the list of releases: %w", err)
	}
	return nil
}

func runSelfUpdate(cmd *cobra.Command, args []string) error {
	exePath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("cannot find the condatainer binary: %w", err)
	}
	if exePath, err = filepath.EvalSymlinks(exePath); err != nil {
		return fmt.Errorf("cannot find the condatainer binary: %w", err)
	}
	if binDir := filepath.Dir(exePath); !utils.CanWriteToDir(binDir) {
		return fmt.Errorf("%s is not writable", binDir)
	}

	utils.PrintMessage("Looking up the latest release")
	release, err := newestRelease(cmd.Context(), selfUpdateDev)
	if err != nil {
		return err
	}
	current, latest := "v"+config.Version, release.TagName

	if cmp := compareVersions(current, latest); cmp >= 0 && !selfUpdateForce {
		if cmp == 0 {
			utils.PrintSuccess("Already on the latest version %s", latest)
		} else {
			utils.PrintSuccess("Already on a newer version %s (latest: %s)", current, latest)
		}
		return nil
	}
	asset, err := release.binary()
	if err != nil {
		return err
	}

	utils.PrintMessage("Current version: %s", current)
	if release.Prerelease {
		utils.PrintMessage("Latest pre-release: %s", latest)
	} else {
		utils.PrintMessage("Latest version: %s", latest)
	}
	if !utils.ShouldAnswerYes() && !selfUpdateForce {
		if !utils.Confirm(cmd.Context(), os.Stdout, fmt.Sprintf("Update to %s? [y/N]: ", latest)) {
			return nil
		}
	}

	utils.PrintMessage("Downloading condatainer %s", latest)
	tempPath := filepath.Join(filepath.Dir(exePath), fmt.Sprintf(".%s.tmp.%d", filepath.Base(exePath), os.Getpid()))
	defer os.Remove(tempPath) //nolint:errcheck // gone once it is in place
	if err := utils.DownloadExecutable(cmd.Context(), asset.BrowserDownloadURL, tempPath); err != nil {
		return fmt.Errorf("cannot download condatainer %s: %w", latest, err)
	}
	if info, err := os.Stat(tempPath); err != nil || info.Size() != asset.Size {
		return errors.New("the downloaded binary is incomplete; run the update again")
	}

	keepPrevious(exePath)
	if err := os.Rename(tempPath, exePath); err != nil {
		return fmt.Errorf("cannot replace %s: %w", exePath, err)
	}
	utils.PrintSuccess("Updated condatainer to %s", latest)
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
