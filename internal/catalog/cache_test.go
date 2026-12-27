package catalog

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCacheRoundTrip(t *testing.T) {
	c := Cache{Dir: t.TempDir(), TTL: time.Minute}
	if err := c.put("https://a.invalid", "index/recipes.json", []byte("hello")); err != nil {
		t.Fatal(err)
	}

	data, fresh := c.get("https://a.invalid", "index/recipes.json")
	if string(data) != "hello" || !fresh {
		t.Errorf("get = %q fresh=%v", data, fresh)
	}
	// Two bases cannot collide.
	if data, _ := c.get("https://b.invalid", "index/recipes.json"); data != nil {
		t.Errorf("a different base read %q", data)
	}
	// A disabled cache stores nothing and reports nothing.
	var off Cache
	if err := off.put("https://a.invalid", "x", []byte("y")); err != nil {
		t.Fatal(err)
	}
	if data, _ := off.get("https://a.invalid", "x"); data != nil {
		t.Error("disabled cache returned data")
	}
}

func TestCacheExpiry(t *testing.T) {
	c := Cache{Dir: t.TempDir(), TTL: time.Hour}
	if err := c.put("base", "p", []byte("v")); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(c.file("base", "p"), old, old); err != nil {
		t.Fatal(err)
	}
	// Expired bytes are still returned, so a failed fetch can serve them.
	data, fresh := c.get("base", "p")
	if string(data) != "v" || fresh {
		t.Errorf("get = %q fresh=%v, want the stale copy", data, fresh)
	}
}

// An expired cache with no route out is the normal state of a compute node.
// The cached copy is served and the source says it happened.
func TestStaleBeatsFailing(t *testing.T) {
	root := fakeSource(t)
	srv := httptest.NewServer(http.FileServer(http.Dir(root)))
	cache := Cache{Dir: t.TempDir(), TTL: time.Hour}

	cat, err := Open(t.Context(), []Spec{{Name: "remote", Base: srv.URL}}, cache)
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.Entries(t.Context())) == 0 {
		t.Fatal("a fresh fetch returned nothing")
	}
	if cat[0].Stale {
		t.Error("a fresh fetch should not be stale")
	}

	// Expire everything cached for this source, then cut the network.
	if err := cache.Expire([]string{srv.URL}); err != nil {
		t.Fatal(err)
	}
	srv.Close()

	offline, err := Open(t.Context(), []Spec{{Name: "remote", Base: srv.URL}}, cache)
	if err != nil {
		t.Fatal(err)
	}
	got := offline.Entries(t.Context())
	if _, ok := got["cellranger/9.0.1"]; !ok {
		t.Error("cached index not served")
	}
	if !offline[0].Stale {
		t.Error("Stale not set after serving an expired copy")
	}

	// With no cache at all, the source offers nothing and records why. Not an
	// error: the catalog is empty, which callers already handle, and the reason
	// lives on the source for one report to cover every source at once.
	bare, err := Open(t.Context(), []Spec{{Name: "remote", Base: srv.URL}}, Cache{})
	if err != nil {
		t.Fatal(err)
	}
	if got := bare.Entries(t.Context()); len(got) != 0 {
		t.Errorf("Entries = %v, want empty", got)
	}
	if bare[0].Err == nil {
		t.Error("an unreachable, uncached source should carry its error")
	}
}

func TestExpireDropsOtherBases(t *testing.T) {
	c := Cache{Dir: t.TempDir(), TTL: time.Hour}
	for _, base := range []string{"kept", "gone"} {
		if err := c.put(base, "index/p", []byte("v")); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Expire([]string{"kept", "never read"}); err != nil {
		t.Fatal(err)
	}
	if data, fresh := c.get("kept", "index/p"); string(data) != "v" || fresh {
		t.Errorf("kept = %q fresh=%v, want the expired copy", data, fresh)
	}
	if data, _ := c.get("gone", "index/p"); data != nil {
		t.Errorf("a base not named still has %q", data)
	}
	if err := (Cache{Dir: filepath.Join(c.Dir, "none")}).Expire(nil); err != nil {
		t.Errorf("a cache not made yet: %v", err)
	}
}

// A file the source answers 404 for is gone, so its expired copy is not served.
func TestNotFoundBeatsStale(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	c := Cache{Dir: t.TempDir(), TTL: time.Hour}
	if err := c.put(srv.URL, HelperIndex, []byte("old")); err != nil {
		t.Fatal(err)
	}
	if err := c.Expire([]string{srv.URL}); err != nil {
		t.Fatal(err)
	}
	h := &httpBackend{src: &Source{Base: srv.URL}, cache: c}
	data, err := h.read(t.Context(), HelperIndex)
	if !errors.Is(err, ErrNotFound) || !errors.Is(err, ErrUnreadable) || h.src.Stale {
		t.Errorf("read = %q, %v, stale=%v, want ErrNotFound", data, err, h.src.Stale)
	}
	if data, _ := c.get(srv.URL, HelperIndex); data != nil {
		t.Errorf("the cache still has %q to serve offline", data)
	}
}

// An answer that is not the file is a failed fetch: the cached copy is served, and stays.
func TestADamagedAnswerNeverReplacesTheCachedCopy(t *testing.T) {
	good := gzipped(t, []byte(`{"schema_version":1,"recipes":{}}`))
	for name, answer := range map[string]struct {
		path, kind string
		body       []byte
	}{
		"a login page":        {RecipeIndex, "text/html; charset=utf-8", []byte("<html>log in</html>")},
		"a cut-off index":     {RecipeIndex, "application/gzip", good[:len(good)-12]},
		"text for an index":   {HelperIndex, "text/plain", []byte("try later")},
		"a page for a recipe": {"recipes/tool/1.0", "text/html", []byte("<html>log in</html>")},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", answer.kind)
			w.Write(answer.body) //nolint:errcheck
		}))
		t.Cleanup(srv.Close)
		c := Cache{Dir: t.TempDir(), TTL: time.Hour}
		h := &httpBackend{src: &Source{Base: srv.URL}, cache: c}
		if _, err := h.read(t.Context(), answer.path); !errors.Is(err, ErrDamaged) {
			t.Errorf("%s: read = %v, want ErrDamaged", name, err)
		}
		if err := c.put(srv.URL, answer.path, good); err != nil {
			t.Fatal(err)
		}
		if err := c.Expire([]string{srv.URL}); err != nil {
			t.Fatal(err)
		}
		data, err := h.read(t.Context(), answer.path)
		if err != nil || !bytes.Equal(data, good) || !h.src.Stale {
			t.Errorf("%s: read = %q, %v, stale=%v; want the cached copy", name, data, err, h.src.Stale)
		}
		if data, _ := c.get(srv.URL, answer.path); !bytes.Equal(data, good) {
			t.Errorf("%s: it replaced the cached copy", name)
		}
	}
}

// A path that leaves the source is refused before anything is read or written.
func TestAPathOutsideTheSourceIsRefused(t *testing.T) {
	root := t.TempDir()
	victim := filepath.Join(root, "victim")
	if err := os.WriteFile(victim, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { asked++ }))
	t.Cleanup(srv.Close)
	src := &Source{Base: srv.URL}
	remote := &httpBackend{src: src, cache: Cache{Dir: filepath.Join(root, "cache")}}
	local := &dirBackend{src: &Source{Base: filepath.Join(root, "cache")}}
	for _, path := range []string{"../victim", "../../victim", "recipes/../../victim", victim, ""} {
		for _, b := range []backend{remote, local} {
			if data, err := b.read(t.Context(), path); !errors.Is(err, ErrOutsideSource) {
				t.Errorf("%T read %q = %q, %v", b, path, data, err)
			}
			if data, err := b.readFresh(t.Context(), path); !errors.Is(err, ErrOutsideSource) {
				t.Errorf("%T readFresh %q = %q, %v", b, path, data, err)
			}
		}
	}
	if data, _ := os.ReadFile(victim); string(data) != "mine" || asked != 0 {
		t.Errorf("victim = %q after %d requests", data, asked)
	}
}
