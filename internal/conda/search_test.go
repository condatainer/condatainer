package conda

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// anaconda answers the API with handler for one test.
func anaconda(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	server := httptest.NewServer(handler)
	old := anacondaURL
	anacondaURL = server.URL
	t.Cleanup(func() { anacondaURL = old; server.Close() })
}

func TestExactSearchTakesTheFirstChannelThatHasTheName(t *testing.T) {
	anaconda(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/package/bioconda/Samtools" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"name":"samtools","files":[
			{"version":"1.9","labels":["main","old"],"attrs":{"subdir":%q}},
			{"version":"1.21","labels":["main"],"attrs":{"subdir":"noarch"}},
			{"version":"1.22","labels":["x_beta"],"attrs":{"subdir":"noarch"}},
			{"version":"1.23","labels":["main","broken"],"attrs":{"subdir":"noarch"}},
			{"version":"2.0","labels":["main"],"attrs":{"subdir":"other-1"}}]}`, CurrentCondaPlatform())
	})
	got, _, err := SearchCondaPackages(context.Background(), "Samtools", []string{"conda-forge", "bioconda"}, false, 0)
	if err != nil || len(got) != 1 || got[0].Name != "samtools" || got[0].Channel != "bioconda" ||
		!slices.Equal(got[0].Versions, []string{"1.21", "1.9"}) {
		t.Errorf("search = %+v, %v; want samtools 1.21 and 1.9 from bioconda", got, err)
	}
	if _, err := Versions(context.Background(), "Samtools"); !errors.Is(err, ErrNoPackage) {
		t.Errorf("Versions in another letter case = %v, want ErrNoPackage", err)
	}
}

func TestExactSearchPassesOverAChannelWithNothingToInstall(t *testing.T) {
	files := map[string]string{
		"/package/beta/x":  `{"version":"3.0","labels":["x_beta"],"attrs":{"subdir":"noarch"}}`,
		"/package/other/x": `{"version":"2.0","labels":["main"],"attrs":{"subdir":"other-1"}}`,
		"/package/good/x":  `{"version":"1.0","labels":["main"],"attrs":{"subdir":"noarch"}}`,
	}
	anaconda(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"name":"x","files":[%s]}`, files[r.URL.Path])
	})
	for _, tc := range []struct {
		channels []string
		want     string
	}{
		{[]string{"beta", "other", "good"}, "good [1.0]"},
		{[]string{"beta", "other"}, "other []"},
		{[]string{"beta"}, ""},
	} {
		results, _, err := SearchCondaPackages(context.Background(), "x", tc.channels, false, 0)
		got := ""
		for _, r := range results {
			got += fmt.Sprintf("%s %v", r.Channel, r.Versions)
		}
		if err != nil || got != tc.want {
			t.Errorf("%v: %q, %v; want %q", tc.channels, got, err, tc.want)
		}
	}
}

func TestExactSearchReadsTheLicenseAndHomepage(t *testing.T) {
	anaconda(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"name":"x","license":"MIT","home":"https://x.org","files":[{"version":"1.0","labels":["main"],"attrs":{"subdir":"noarch"}}]}`)
	})
	got, _, err := SearchCondaPackages(context.Background(), "x", []string{"bioconda"}, false, 0)
	if err != nil || len(got) != 1 || got[0].License != "MIT" || got[0].Home != "https://x.org" {
		t.Errorf("search = %+v, %v", got, err)
	}
}

func TestSearchSendsTheNameAsTyped(t *testing.T) {
	const name = "a/b?c&limit=1"
	var paths, names []string
	anaconda(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search" {
			names = append(names, r.URL.Query().Get("name")+" "+r.URL.Query().Get("limit"))
			fmt.Fprint(w, "[]")
			return
		}
		paths = append(paths, r.URL.Path)
		http.NotFound(w, r)
	})
	for _, fuzzy := range []bool{false, true} {
		if got, _, err := SearchCondaPackages(context.Background(), name, []string{"bioconda"}, fuzzy, 7); err != nil || len(got) != 0 {
			t.Errorf("fuzzy %v: search = %v, %v; want nothing", fuzzy, got, err)
		}
	}
	if !slices.Equal(paths, []string{"/package/bioconda/" + name}) || !slices.Equal(names, []string{name + " 7", name + " 7"}) {
		t.Errorf("sent %q and %q", paths, names)
	}
}

func TestAFailedRequestIsNoMiss(t *testing.T) {
	anaconda(t, func(w http.ResponseWriter, r *http.Request) {
		// The second channel, and the second platform, would answer.
		if strings.Contains(r.URL.Path, "bioconda") || r.URL.Query().Get("platform") == "noarch" {
			fmt.Fprint(w, "[]")
			return
		}
		w.WriteHeader(http.StatusBadGateway)
	})
	for _, fuzzy := range []bool{false, true} {
		_, _, err := SearchCondaPackages(context.Background(), "x", []string{"conda-forge", "bioconda"}, fuzzy, 5)
		if err == nil || err.Error() != "anaconda.org answered HTTP 502" {
			t.Errorf("fuzzy %v: err = %v, want the status", fuzzy, err)
		}
	}

	server := httptest.NewServer(nil)
	server.Close()
	anacondaURL = server.URL
	_, _, err := SearchCondaPackages(context.Background(), "x", []string{"bioconda"}, false, 0)
	if err == nil || !strings.HasPrefix(err.Error(), "cannot reach anaconda.org: ") || strings.Contains(err.Error(), "http://") {
		t.Errorf("no connection: err = %v", err)
	}
}
