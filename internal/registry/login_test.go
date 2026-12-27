package registry

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/credential"
)

func TestLoginAndLogoutRejectATargetThatIsNotAHostOrRepository(t *testing.T) {
	useLayers(t, map[string]map[string]string{"user": {}})
	for _, target := range []string{"", "ghcr.io//lab", "ghcr.io/my lab", "https://ghcr.io/lab@x"} {
		if err := Login(t.Context(), target, "user", "user", "token"); err == nil {
			t.Errorf("Login(%q) accepted it", target)
		}
		if err := Logout(t.Context(), target, "user"); err == nil {
			t.Errorf("Logout(%q) accepted it", target)
		}
	}
}

func TestLogoutRemovesOnlyTheNamedKey(t *testing.T) {
	files := useLayers(t, map[string]map[string]string{"user": {
		"ghcr.io": "host", "ghcr.io/my-lab/rnaseq": "repo",
	}})
	if err := Logout(t.Context(), "ghcr.io/my-lab/rnaseq", "user"); err != nil {
		t.Fatal(err)
	}
	stored, unread := credential.List([]credential.File{files["user"]}, credential.Registry)
	if len(unread) != 0 {
		t.Fatal(unread)
	}
	if len(stored) != 1 || stored[0].Key != "ghcr.io" {
		t.Errorf("stored = %+v, want only the host entry", stored)
	}
	if err := Logout(t.Context(), "ghcr.io/my-lab/rnaseq", "user"); err == nil {
		t.Error("removing a missing credential succeeded")
	}
}

// A host has no case, so a login is found however its host was typed, at login and at use.
func TestALoginIsFoundWhateverItsCase(t *testing.T) {
	t.Setenv(EnvGitHubToken, "")
	useLayers(t, map[string]map[string]string{"user": {}})
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	_, port, _ := strings.Cut(strings.TrimPrefix(server.URL, "http://"), ":")

	if err := Login(t.Context(), "LocalHost:"+port+"/My-Lab", "user", "bob", "token"); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"localhost:" + port + "/my-lab/cnt", "LOCALHOST:" + port + "/my-lab/cnt"} {
		if found, ok := CredentialFor(t.Context(), ref); !ok || found.Username != "bob" {
			t.Errorf("CredentialFor(%s) = %+v, %v; want bob's login", ref, found, ok)
		}
	}
	if err := Logout(t.Context(), "LOCALHOST:"+port+"/my-lab", "user"); err != nil {
		t.Errorf("Logout: %v", err)
	}
}
