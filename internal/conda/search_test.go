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
			{"version":"1.9","attrs":{"subdir":%q}},
			{"version":"1.21","attrs":{"subdir":"noarch"}},
			{"version":"2.0","attrs":{"subdir":"other-1"}}]}`, CurrentCondaPlatform())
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
