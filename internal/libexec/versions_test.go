package libexec

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// serveStatuses answers each request with the next status, and the last one for the rest.
// It returns the URL, a count of requests and the Authorization header of the last one.
func serveStatuses(t *testing.T, header http.Header, statuses ...int) (url string, calls *int, auth *string) {
	t.Helper()
	calls, auth = new(int), new(string)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*auth = r.Header.Get("Authorization")
		status := statuses[min(*calls, len(statuses)-1)]
		*calls++
		for k, v := range header {
			w.Header()[k] = v
		}
		w.WriteHeader(status)
		if status == http.StatusOK {
			w.Write([]byte(`[]`))
		}
	}))
	t.Cleanup(srv.Close)
	oldAPI, oldWaits := githubAPI, retryWaits
	githubAPI, retryWaits = srv.URL+"/", []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { githubAPI, retryWaits = oldAPI, oldWaits })
	return srv.URL + "/releases", calls, auth
}

func TestGetJSONSendsTheTokenToTheGitHubAPIOnly(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "secret")
	url, _, auth := serveStatuses(t, nil, http.StatusOK)
	var out []string
	if err := getJSON(context.Background(), url, &out); err != nil {
		t.Fatal(err)
	}
	if *auth != "Bearer secret" {
		t.Errorf("Authorization = %q, want the bearer token", *auth)
	}

	githubAPI = "https://api.github.com/"
	if err := getJSON(context.Background(), url, &out); err != nil {
		t.Fatal(err)
	}
	if *auth != "" {
		t.Errorf("Authorization = %q for another host, want none", *auth)
	}
}

func TestGetJSONTriesAgainAFailureThatMayPass(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusTooManyRequests, http.StatusBadGateway} {
		url, calls, _ := serveStatuses(t, nil, status, http.StatusOK)
		var out []string
		if err := getJSON(context.Background(), url, &out); err != nil {
			t.Errorf("HTTP %d then 200: %v", status, err)
		}
		if *calls != 2 {
			t.Errorf("HTTP %d then 200: %d requests, want 2", status, *calls)
		}
	}
}

func TestGetJSONGivesUpAfterTheWaits(t *testing.T) {
	url, calls, _ := serveStatuses(t, nil, http.StatusBadGateway)
	var out []string
	err := getJSON(context.Background(), url, &out)
	if err == nil || !strings.Contains(err.Error(), "HTTP 502") {
		t.Fatalf("error = %v, want HTTP 502", err)
	}
	if want := len(retryWaits) + 1; *calls != want {
		t.Errorf("%d requests, want %d", *calls, want)
	}
}

func TestGetJSONDoesNotRetryAnAnswerThatWillNotChange(t *testing.T) {
	used := http.Header{"X-Ratelimit-Remaining": {"0"}}
	for name, tc := range map[string]struct {
		header http.Header
		status int
	}{
		"not found":  {nil, http.StatusNotFound},
		"limit used": {used, http.StatusForbidden},
	} {
		url, calls, _ := serveStatuses(t, tc.header, tc.status)
		var out []string
		if err := getJSON(context.Background(), url, &out); err == nil {
			t.Errorf("%s: no error", name)
		}
		if *calls != 1 {
			t.Errorf("%s: %d requests, want 1", name, *calls)
		}
	}
}

func TestGetJSONNamesTheLimitAndTheTokenOnlyWhenNoneIsSet(t *testing.T) {
	used := http.Header{"X-Ratelimit-Remaining": {"0"}}
	for token, wantHint := range map[string]bool{"": true, "secret": false} {
		t.Setenv("GITHUB_TOKEN", token)
		url, _, _ := serveStatuses(t, used, http.StatusForbidden)
		var out []string
		err := getJSON(context.Background(), url, &out)
		if err == nil || !strings.Contains(err.Error(), "HTTP 403, the request limit is used up") {
			t.Fatalf("token %q: error = %v, want the limit named", token, err)
		}
		if got := strings.Contains(err.Error(), "set GITHUB_TOKEN"); got != wantHint {
			t.Errorf("token %q: hint present = %v, want %v (%v)", token, got, wantHint, err)
		}
	}
}
