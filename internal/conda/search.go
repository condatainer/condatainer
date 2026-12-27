package conda

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/utils"
)

// anacondaURL is the anaconda.org API, a variable so a test can name its own server.
var anacondaURL = "https://api.anaconda.org"

const (
	// MaxSearchLimit is the most results one request to the search API may ask for.
	MaxSearchLimit = 1000
	// answerTimeout is how long anaconda.org may take to begin an answer.
	answerTimeout = 30 * time.Second
	// summaryTimeout bounds a whole summary lookup, which nothing depends on.
	summaryTimeout = 10 * time.Second
)

// errNotListed reports that anaconda.org has no such channel or package.
var errNotListed = errors.New("not on anaconda.org")

// getJSON decodes the answer of the anaconda.org API at path into v.
//   - An answer of 404 is errNotListed. Any other failure says that anaconda.org could not be read.
//   - The total time is not limited, since the record of a package with many files is large.
func getJSON(ctx context.Context, path string, v any) error {
	ctx, guard := utils.NewGuard(ctx, 0, 0)
	defer guard.Stop()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = answerTimeout
	defer transport.CloseIdleConnections()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, anacondaURL+path, nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		// The URL in a url.Error says nothing the message does not.
		if wrapped := new(url.Error); errors.As(err, &wrapped) {
			err = wrapped.Err
		}
		return fmt.Errorf("cannot reach anaconda.org: %w", guard.Err(err))
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return errNotListed
	default:
		return fmt.Errorf("anaconda.org answered HTTP %d", resp.StatusCode)
	}
	if err := json.NewDecoder(guard.Body(resp.Body)).Decode(v); err != nil {
		return fmt.Errorf("cannot read the answer of anaconda.org: %w", guard.Err(err))
	}
	return nil
}

// packagePath is the API path of a package in a channel.
func packagePath(channel, name string) string {
	return "/package/" + url.PathEscape(channel) + "/" + url.PathEscape(name)
}

// FetchCondaSummary queries the anaconda.org API for a package summary.
//   - Channels are tried in the order provided; returns "" if not found or on error.
//   - The summary is truncated to at most 100 words.
func FetchCondaSummary(ctx context.Context, packageName string, channels []string) string {
	ctx, cancel := context.WithTimeout(ctx, summaryTimeout)
	defer cancel()
	for _, channel := range channels {
		var result struct {
			Summary string `json:"summary"`
		}
		if err := getJSON(ctx, packagePath(channel, packageName), &result); err == nil && result.Summary != "" {
			return truncateWords(result.Summary, 100)
		}
	}
	return ""
}

// CondaSearchResult holds a single result from the anaconda.org search API.
type CondaSearchResult struct {
	Name      string   `json:"name"`
	Channel   string   `json:"owner"` // anaconda.org uses "owner" for the channel name
	Summary   string   `json:"summary"`
	Versions  []string `json:"versions"`
	Platforms []string `json:"conda_platforms"` // supported conda platforms, e.g. ["linux-64", "osx-arm64"]
	License   string   `json:"license"`
	Home      string   `json:"home"`
}

// SearchCondaPackages looks up conda packages on anaconda.org, versions sorted newest first.
//   - Exact match: queries each channel in order and returns the first that an install would take the package from.
//   - Fuzzy match: two /search requests, one for the current platform and one for noarch, merged.
//   - Two are needed because the API takes one platform and drops noarch-only packages when one is set.
//   - A name matches in any letter case, and the result has the name as the channel writes it.
//   - A failed request is an error, never a miss.
//   - capped is true when a request hit the limit and results may be incomplete.
//   - limit is for a fuzzy match, from 1 to MaxSearchLimit.
func SearchCondaPackages(ctx context.Context, name string, channels []string, fuzzy bool, limit int) ([]CondaSearchResult, bool, error) {
	if fuzzy {
		return searchCondaFuzzy(ctx, name, channels, limit)
	}
	results, err := searchCondaExact(ctx, name, channels)
	return results, false, err
}

// CurrentCondaPlatform returns the conda platform string for the current OS and
// architecture, e.g. "linux-64", "linux-aarch64", "osx-arm64".
// Note: Linux ARM64 is "linux-aarch64" while macOS ARM64 is "osx-arm64".
func CurrentCondaPlatform() string {
	goos := runtime.GOOS
	goarch := runtime.GOARCH
	condaOS := map[string]string{"linux": "linux", "darwin": "osx", "windows": "win"}[goos]
	if condaOS == "" {
		return ""
	}
	var condaArch string
	switch goarch {
	case "amd64":
		condaArch = "64"
	case "386":
		condaArch = "32"
	case "arm64":
		if goos == "linux" {
			condaArch = "aarch64"
		} else {
			condaArch = "arm64"
		}
	case "ppc64le":
		condaArch = "ppc64le"
	default:
		return ""
	}
	return condaOS + "-" + condaArch
}

const (
	// mainLabel is the label of the files a channel serves under its plain name.
	mainLabel = "main"
	// brokenLabel is the label of a withdrawn file, which is not served even with mainLabel.
	brokenLabel = "broken"
)

// searchCondaExact queries each channel's package API in order and returns the first channel that has a version to install.
//   - A version counts when a file of it has the main label, is not broken, and is for the current platform or noarch.
//   - When every channel has the package for other platforms only, the first of them is returned with no versions.
func searchCondaExact(ctx context.Context, name string, channels []string) ([]CondaSearchResult, error) {
	currentPlatform := CurrentCondaPlatform()
	var otherPlatforms []CondaSearchResult
	for _, ch := range channels {
		var pkg struct {
			Name      string   `json:"name"`
			Summary   string   `json:"summary"`
			Platforms []string `json:"conda_platforms"`
			License   string   `json:"license"`
			Home      string   `json:"home"`
			Files     []struct {
				Version string   `json:"version"`
				Labels  []string `json:"labels"`
				Attrs   struct {
					Subdir string `json:"subdir"`
				} `json:"attrs"`
			} `json:"files"`
		}
		err := getJSON(ctx, packagePath(ch, name), &pkg)
		if errors.Is(err, errNotListed) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !strings.EqualFold(pkg.Name, name) {
			continue
		}
		served := false
		seen := make(map[string]bool)
		for _, f := range pkg.Files {
			if !slices.Contains(f.Labels, mainLabel) || slices.Contains(f.Labels, brokenLabel) {
				continue
			}
			served = true
			subdir := f.Attrs.Subdir
			if currentPlatform == "" || subdir == currentPlatform || subdir == "noarch" {
				seen[f.Version] = true
			}
		}
		if !served {
			continue
		}
		versions := slices.Collect(maps.Keys(seen))
		result := []CondaSearchResult{{
			Name:      pkg.Name,
			Channel:   ch,
			Summary:   truncateWords(pkg.Summary, 100),
			Versions:  utils.SortVersionsDescending(versions),
			Platforms: pkg.Platforms,
			License:   pkg.License,
			Home:      pkg.Home,
		}}
		if len(versions) > 0 {
			return result, nil
		}
		if otherPlatforms == nil {
			otherPlatforms = result
		}
	}
	return otherPlatforms, nil
}

// searchCondaFuzzy queries the anaconda.org /search API twice — once for the current platform and once for noarch — then merges and deduplicates results.
//   - Results are channel-filtered client-side.
//   - Returns capped=true if either request hit the limit.
func searchCondaFuzzy(ctx context.Context, name string, channels []string, limit int) ([]CondaSearchResult, bool, error) {
	// The API only accepts a single platform value and drops noarch-only packages
	// when platform is set. Query platform and noarch separately, then merge.
	platform := CurrentCondaPlatform()
	platforms := []string{"noarch"}
	if platform != "" {
		platforms = append([]string{platform}, platforms...)
	}

	// index by channel/name so versions from both requests can be merged
	type entry struct {
		result   CondaSearchResult
		versions map[string]bool
	}
	index := make(map[string]*entry)
	var order []string // preserve insertion order for stable sort base
	var capped bool
	for _, plat := range platforms {
		query := url.Values{"name": {name}, "limit": {strconv.Itoa(limit)}, "platform": {plat}}
		var batch []CondaSearchResult
		if err := getJSON(ctx, "/search?"+query.Encode(), &batch); err != nil {
			return nil, false, err
		}
		if len(batch) >= limit {
			capped = true
		}
		for _, r := range batch {
			key := r.Channel + "/" + r.Name
			if e, ok := index[key]; ok {
				// Merge versions from the second request
				for _, v := range r.Versions {
					e.versions[v] = true
				}
			} else {
				vset := make(map[string]bool, len(r.Versions))
				for _, v := range r.Versions {
					vset[v] = true
				}
				index[key] = &entry{result: r, versions: vset}
				order = append(order, key)
			}
		}
	}

	allowed := make(map[string]bool, len(channels))
	for _, ch := range channels {
		allowed[ch] = true
	}

	var filtered []CondaSearchResult
	for _, key := range order {
		e := index[key]
		if len(channels) > 0 && !allowed[e.result.Channel] {
			continue
		}
		vs := make([]string, 0, len(e.versions))
		for v := range e.versions {
			vs = append(vs, v)
		}
		e.result.Versions = utils.SortVersionsDescending(vs)
		filtered = append(filtered, e.result)
	}

	// Sort results alphabetically by name
	sort.Slice(filtered, func(i, j int) bool {
		return filtered[i].Name < filtered[j].Name
	})

	return filtered, capped, nil
}

// truncateWords returns s truncated to at most n words, appending "..." if truncated.
func truncateWords(s string, n int) string {
	words := strings.Fields(s)
	if len(words) <= n {
		return s
	}
	return strings.Join(words[:n], " ") + "..."
}
