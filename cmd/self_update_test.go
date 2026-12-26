package cmd

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		v1, v2 string
		want   int
	}{
		{"v1.2.3", "v1.2.3", 0},
		{"1.2.3", "v1.2.3", 0},
		{"v1.2.3-alpha", "v1.2.3", -1},
		{"v1.2.3", "v1.2.3-alpha", 1},
		{"v1.2.3-alpha", "v1.2.3-beta", -1},
		{"v1.2.3+001", "v1.2.3+002", -1},
		{"v1.2.4", "v1.2.3+999", 1},
	}
	for _, c := range cases {
		got := compareVersions(c.v1, c.v2)
		if got != c.want {
			t.Errorf("compareVersions(%q,%q) = %d; want %d", c.v1, c.v2, got, c.want)
		}
	}
}

// The replaced binary stays reachable under a hidden name until the next
// update, which replaces it.
func TestKeepPreviousHoldsTheReplacedBinary(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "condatainer")
	prev := filepath.Join(dir, ".condatainer.prev")
	for _, content := range []string{"v1", "v2"} {
		if err := os.WriteFile(exe, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
		keepPrevious(exe)
		if err := os.Rename(exe, exe+".gone"); err != nil { // the update's rename drops this name
			t.Fatal(err)
		}
		if got, err := os.ReadFile(prev); err != nil || string(got) != content {
			t.Fatalf(".prev = %q, %v; want the replaced %q", got, err, content)
		}
	}
}

func TestAuthorizeGitHubSendsTheTokenToTheGitHubAPIOnly(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "secret")
	for url, want := range map[string]string{
		"https://api.github.com/repos/o/r/releases": "Bearer secret",
		"https://github.com/o/r/releases":           "",
		"https://example.org/releases":              "",
	} {
		req, err := http.NewRequest(http.MethodGet, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		authorizeGitHub(req)
		if got := req.Header.Get("Authorization"); got != want {
			t.Errorf("%s: Authorization = %q, want %q", url, got, want)
		}
	}

	t.Setenv("GITHUB_TOKEN", "")
	req, _ := http.NewRequest(http.MethodGet, "https://api.github.com/x", nil)
	authorizeGitHub(req)
	if got := req.Header.Get("Authorization"); got != "" {
		t.Errorf("no token: Authorization = %q, want none", got)
	}
}

// serveSelfReleases answers the release list with body and the latest release with latest.
func serveSelfReleases(t *testing.T, latest, body string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/latest") {
			fmt.Fprint(w, latest)
			return
		}
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	old := githubReleases
	githubReleases = srv.URL + "/releases"
	t.Cleanup(func() { githubReleases = old })
}

func TestNewestReleaseTakesTheHighestVersion(t *testing.T) {
	serveSelfReleases(t, `{"tag_name":"v1.2.0"}`, `[
		{"tag_name":"v1.1.9"},
		{"tag_name":"nightly","prerelease":true},
		{"tag_name":"v9.0.0","draft":true},
		{"tag_name":"v1.3.0-rc1","prerelease":true},
		{"tag_name":"v1.2.0"}]`)
	for dev, want := range map[bool]string{false: "v1.2.0", true: "v1.3.0-rc1"} {
		if got, err := newestRelease(t.Context(), dev); err != nil || got.TagName != want {
			t.Errorf("dev=%v: %s, %v, want %s", dev, got.TagName, err, want)
		}
	}
	serveSelfReleases(t, "", `[]`)
	if _, err := newestRelease(t.Context(), true); !errors.Is(err, errNoRelease) {
		t.Errorf("no releases: %v, want errNoRelease", err)
	}
}

func TestReleaseBinaryIsTheOneForThisSystem(t *testing.T) {
	mine := fmt.Sprintf("condatainer_%s_%s", runtime.GOOS, runtime.GOARCH)
	r := selfRelease{TagName: "v1", Assets: []selfReleaseAsset{{Name: "condatainer_plan9_mips"}, {Name: mine}}}
	if a, err := r.binary(); err != nil || a.Name != mine {
		t.Errorf("binary = %q, %v, want %s", a.Name, err, mine)
	}
	r.Assets = r.Assets[:1]
	if _, err := r.binary(); err == nil || !strings.Contains(err.Error(), "release v1 has no binary for") {
		t.Errorf("err = %v, want it to name the release", err)
	}
}
