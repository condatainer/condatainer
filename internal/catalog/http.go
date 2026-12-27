package catalog

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	neturl "net/url"
	"slices"
	"time"

	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/utils"
)

// maxIndexSize bounds what a fetch will read, so a wrong URL cannot pull an
// unbounded body into memory.
const maxIndexSize = 32 << 20

// httpBackend reads a source over HTTP, where there is no directory listing and
// no cheap way to read a hundred recipes — hence the generated index.
type httpBackend struct {
	src    *Source
	cache  Cache
	client *http.Client
}

// read returns one file of the source, from the cache while that is fresh.
//   - Only a file that checkContent accepts is cached. Anything else is a failed fetch, so it never replaces a good copy.
func (h *httpBackend) read(ctx context.Context, path string) ([]byte, error) {
	if err := checkPath(path); err != nil {
		return nil, err
	}
	if data, fresh := h.cache.get(h.src.Base, path); fresh {
		return data, nil
	}

	data, err := h.fetch(ctx, path)
	if err == nil {
		err = checkContent(path, data)
	}
	if err == nil {
		_ = h.cache.put(h.src.Base, path, data)
		return data, nil
	}

	// A 404 is an answer: the file is gone, and so is its cached copy.
	if errors.Is(err, ErrNotFound) {
		h.cache.remove(h.src.Base, path)
		return nil, err
	}

	// Expired with no route out is the normal state of a compute node, not an
	// error. Serve what is cached and say that it happened.
	if stale, _ := h.cache.get(h.src.Base, path); stale != nil {
		h.src.Stale = true
		return stale, nil
	}
	return nil, err
}

// readFresh fetches one file past the cache, and does not cache it.
func (h *httpBackend) readFresh(ctx context.Context, path string) ([]byte, error) {
	if err := checkPath(path); err != nil {
		return nil, err
	}
	return h.fetch(ctx, path)
}

// checkContent reports an index or a descriptor that does not decode as ErrDamaged. What it says is the reader's to check.
func checkContent(path string, data []byte) error {
	switch path {
	case RecipeIndex, HelperIndex:
		text, err := gunzip(data)
		if err != nil {
			return fmt.Errorf("%s: %w: %w", path, ErrDamaged, err)
		}
		data = text
	case descriptorFile:
	default:
		return nil
	}
	if !json.Valid(data) {
		return fmt.Errorf("%s: %w: it is not JSON", path, ErrDamaged)
	}
	return nil
}

// fetch reads one file of the source, sending its token when it has one.
//   - A 401 with the token is retried once without it. If that answers, the token is set aside for later reads and TokenRefused is set.
//   - If that is refused too, the error is ErrTokenRefused naming where the token is stored.
func (h *httpBackend) fetch(ctx context.Context, path string) ([]byte, error) {
	token := h.src.Token
	if h.src.TokenRefused {
		token = nil
	}
	data, status, err := h.get(ctx, path, token)
	if status != http.StatusUnauthorized || token == nil {
		return data, err
	}
	data, status, err = h.get(ctx, path, nil)
	switch {
	case err == nil:
		h.src.TokenRefused = true
		return data, nil
	case status == http.StatusUnauthorized || status == http.StatusNotFound:
		return nil, fmt.Errorf("%w: %s", ErrTokenRefused, token)
	}
	return nil, err
}

// get sends one GET the way the source's host serves a file, with the token when set, and reports the status alongside any error.
//   - A web page is ErrDamaged. A login or proxy page answers 200 for any file, and no file of a source is one.
func (h *httpBackend) get(ctx context.Context, path string, token *Token) ([]byte, int, error) {
	api := hostFor(h.src.Base)
	url := api.fileURL(h.src.Base, path)
	ctx, g := utils.NewGuard(ctx, indexConnect, indexIdle)
	defer g.Stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, 0, err
	}
	if token != nil {
		api.authorize(req, token.secret)
	}
	resp, err := h.httpClient().Do(req)
	if err != nil {
		if timedOut := g.Err(err); timedOut != err {
			return nil, 0, fmt.Errorf("%s: %w", url, timedOut)
		}
		if bad := (*neturl.Error)(nil); errors.As(err, &bad) {
			err = bad.Err // the caller names the source, so the request is left out
		}
		return nil, 0, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, resp.StatusCode, fmt.Errorf("%s: %s: %w", url, resp.Status, ErrNotFound)
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, resp.StatusCode, fmt.Errorf("%s: %s: %w", url, resp.Status, ErrUnreadable)
	default:
		return nil, resp.StatusCode, fmt.Errorf("%s: %s", url, resp.Status)
	}
	if kind, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); kind == "text/html" {
		return nil, resp.StatusCode, fmt.Errorf("%s: %w: it is a web page", url, ErrDamaged)
	}
	data, err := io.ReadAll(io.LimitReader(g.Body(resp.Body), maxIndexSize))
	if timedOut := g.Err(err); timedOut != err {
		err = fmt.Errorf("%s: %w", url, timedOut)
	}
	return data, resp.StatusCode, err
}

// The limits of a read of a source, variables so a test can shorten them.
var (
	indexConnect = utils.DefaultConnectTimeout
	indexIdle    = utils.DefaultIdleTimeout
)

// indexHeaderTimeout is how long a source may take to answer before it sends anything.
const indexHeaderTimeout = time.Minute

// indexClient is shared, so its connections are reused. It has no limit on the total time of a read: the guard ends one that cannot connect or goes quiet.
var indexClient = &http.Client{Transport: func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = indexHeaderTimeout
	return t
}()}

func (h *httpBackend) httpClient() *http.Client {
	if h.client != nil {
		return h.client
	}
	return indexClient
}

// entries reads the generated index, which a source publishes compressed only.
//   - An entry for a newer client is skipped, and its deps, ph and arch are never decoded.
func (h *httpBackend) entries(ctx context.Context) (map[string]*recipe.Entry, []SkippedRecipe, error) {
	gz, err := h.read(ctx, RecipeIndex)
	if err != nil {
		return nil, nil, err
	}
	data, err := gunzip(gz)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %s: %w", h.src.Name, RecipeIndex, err)
	}
	var raw map[string]json.RawMessage
	if err := DecodeIndex(data, "recipes", &raw); err != nil {
		return nil, nil, fmt.Errorf("%s index: %w", h.src.Name, err)
	}
	out := make(map[string]*recipe.Entry, len(raw))
	var skipped []SkippedRecipe
	for _, name := range slices.Sorted(maps.Keys(raw)) {
		var head struct {
			Path           string `json:"path"`
			Description    string `json:"description"`
			URL            string `json:"url"`
			TargetTemplate string `json:"target_template"`
			MinVersion     string `json:"min_version"`
		}
		if err := json.Unmarshal(raw[name], &head); err != nil {
			return nil, nil, fmt.Errorf("%s index: %s: %w", h.src.Name, name, err)
		}
		if tooNew(head.MinVersion) {
			skipped = append(skipped, skipNewer(name, &recipe.Entry{Path: head.Path, Description: head.Description,
				URL: head.URL, TargetTemplate: head.TargetTemplate, MinVersion: head.MinVersion}))
			continue
		}
		e := &recipe.Entry{}
		if err := json.Unmarshal(raw[name], e); err != nil {
			return nil, nil, fmt.Errorf("%s index: %s: %w", h.src.Name, name, err)
		}
		e.Derive(name)
		out[name] = e
	}
	return out, skipped, nil
}

// gunzip reads a gzip file, up to maxIndexSize.
func gunzip(data []byte) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	return io.ReadAll(io.LimitReader(zr, maxIndexSize))
}
