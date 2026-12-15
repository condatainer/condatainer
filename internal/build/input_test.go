package build

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/utils"
)

func sumOf(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func TestFetchSourcesRecordsWhatArrived(t *testing.T) {
	const gtf, genome = "annotation bytes", "assembly bytes"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/gtf":
			w.Write([]byte(gtf)) //nolint:errcheck
		case "/genome":
			w.Write([]byte(genome)) //nolint:errcheck
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	got, _, err := fetchInputs(context.Background(), []recipe.Input{
		{Name: "gtf", URL: srv.URL + "/gtf"},
		{Name: "genome", URL: srv.URL + "/genome"},
	}, filepath.Join(dir, "inputs"))
	if err != nil {
		t.Fatal(err)
	}

	want := []meta.InputFile{
		{Name: "gtf", SHA256: sumOf(gtf)},
		{Name: "genome", SHA256: sumOf(genome)},
	}
	if len(got) != len(want) {
		t.Fatalf("fetched %d inputs, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("input %d = %+v, want %+v", i, got[i], want[i])
		}
	}

	// The body reads the file, not the hash, so it has to actually be there.
	data, err := os.ReadFile(filepath.Join(dir, "inputs", "gtf", "gtf"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != gtf {
		t.Errorf("file holds %q, want %q", data, gtf)
	}
}

// A truncated download must fail rather than be hashed: its digest would be a
// perfectly good digest for bytes nobody wants.
func TestShortReadFailsAndLeavesNothingBehind(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.Write([]byte("only twenty bytes...")) //nolint:errcheck
	}))
	defer srv.Close()

	dir := t.TempDir()
	_, _, err := fetchInputs(context.Background(),
		[]recipe.Input{{Name: "gtf", URL: srv.URL}}, dir)
	if err == nil {
		t.Fatal("a short read was accepted")
	}

	entries, readErr := os.ReadDir(filepath.Join(dir, "gtf"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	for _, e := range entries {
		t.Errorf("left %q behind; a partial download must be removed", e.Name())
	}
}

func TestSourceEnvNamesWhatArrived(t *testing.T) {
	got := inputEnvFor([]meta.InputFile{{Name: "gtf"}, {Name: "genome"}},
		map[string]string{"gtf": "v49.gtf.gz", "genome": "genome"})
	want := []string{"CNT_BUILD_INPUT_gtf=/cnt_input/gtf/v49.gtf.gz", "CNT_BUILD_INPUT_genome=/cnt_input/genome/genome"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("env = %v, want %v", got, want)
	}
}

// A file keeps the name its link or path gives it, and takes the input's name when that one is unusable.
func TestInputFileName(t *testing.T) {
	long := strings.Repeat("a", 200)
	for link, want := range map[string]string{
		"https://x.invalid/dl/turbovnc_3.1_amd64.deb":     "turbovnc_3.1_amd64.deb",
		"https://x.invalid/a.tar.gz?Signature=SECRET#top": "a.tar.gz",
		"https://x.invalid/rstudio-2024.04.2%2B764.deb":   "rstudio-2024.04.2+764.deb",
		"https://x.invalid/parts/data.7z.001":             "data.7z.001",
		"https://x.invalid/" + long:                       long,
		"https://x.invalid/" + long + "a":                 "pkg",
		"https://x.invalid/download?file=a.deb":           "download",
		"https://x.invalid/dir/":                          "pkg",
		"https://x.invalid":                               "pkg",
		"https://x.invalid/..":                            "pkg",
		"https://x.invalid/.hidden":                       "pkg",
		"https://x.invalid/-rf":                           "pkg",
		"https://x.invalid/a%20b.deb":                     "pkg",
		"https://x.invalid/a%2Fb.deb":                     "pkg",
		"https://x.invalid/$(id).deb":                     "pkg",
		"/data/downloads/cellranger-9.0.1.tar.gz":         "cellranger-9.0.1.tar.gz",
		"/data/downloads/what?.tar.gz":                    "pkg",
	} {
		if got := inputFileName(recipe.Input{Name: "pkg", URL: link}); got != want {
			t.Errorf("inputFileName(%q) = %q, want %q", link, got, want)
		}
	}
}

// Two inputs whose links end in one file name stay two files.
func TestFetchKeepsTwoInputsOfOneFileNameApart(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(r.URL.Path)) //nolint:errcheck
	}))
	defer srv.Close()

	dir := t.TempDir()
	_, files, err := fetchInputs(context.Background(), []recipe.Input{
		{Name: "human", URL: srv.URL + "/human/genome.fa.gz"},
		{Name: "mouse", URL: srv.URL + "/mouse/genome.fa.gz"},
	}, dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"human", "mouse"} {
		data, err := os.ReadFile(filepath.Join(dir, name, files[name]))
		if want := "/" + name + "/genome.fa.gz"; err != nil || string(data) != want {
			t.Errorf("%s holds %q, %v; want %q", name, data, err, want)
		}
	}
}

// A vendor download link carries an auth token in its query. Nothing that
// reaches a log may hold one.
func TestHostOfKeepsOnlyTheHost(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"https://cf.10xgenomics.com/rel/cellranger-9.0.1.tar.gz?Expires=1&Signature=SECRET", "cf.10xgenomics.com"},
		{"https://ftp.ebi.ac.uk/pub/gencode/v49.gtf.gz", "ftp.ebi.ac.uk"},
		{"example.invalid", "example.invalid"},
	} {
		if got := hostOf(tc.in); got != tc.want {
			t.Errorf("hostOf(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if strings.Contains(hostOf(tc.in), "SECRET") {
			t.Errorf("hostOf(%q) leaked the query", tc.in)
		}
	}
}

// A compute node with no route out reaches the internet through the tunnel that
// sets http_proxy, so a transport that ignored the environment would fail exactly
// where the proxy exists to help. A bare http.Transport has no Proxy, which is
// what this guards.
//
// Not driven through a live proxy: ProxyFromEnvironment reads the environment
// once per process, so a test cannot set it after another has already fetched.
// A server that labels a .gz file Content-Encoding: gzip must not have it
// decoded: the recipe and the recorded digest are about the published bytes.
func TestFetchKeepsTheBytesTheServerSent(t *testing.T) {
	var packed bytes.Buffer
	zw := gzip.NewWriter(&packed)
	zw.Write([]byte("annotation bytes")) //nolint:errcheck
	zw.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Write(packed.Bytes()) //nolint:errcheck
	}))
	defer srv.Close()

	dir := t.TempDir()
	got, _, err := fetchInputs(context.Background(), []recipe.Input{{Name: "gtf", URL: srv.URL}}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if want := sumOf(packed.String()); got[0].SHA256 != want {
		t.Errorf("digest = %s, want %s (the gzip bytes as sent)", got[0].SHA256, want)
	}
}

// A connection that goes quiet mid-body must fail rather than hang the build.
func TestStalledTransferFailsAndLeavesNothingBehind(t *testing.T) {
	old := inputIdleTimeout
	inputIdleTimeout = 100 * time.Millisecond
	defer func() { inputIdleTimeout = old }()

	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.Write([]byte("partial")) //nolint:errcheck
		w.(http.Flusher).Flush()
		<-release
	}))
	defer srv.Close()
	defer close(release)

	dir := t.TempDir()
	_, _, err := fetchInputs(context.Background(), []recipe.Input{{Name: "gtf", URL: srv.URL}}, dir)
	if !errors.Is(err, utils.ErrIdleTimeout) {
		t.Fatalf("error = %v, want a stalled transfer", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "gtf", "gtf.part")); !os.IsNotExist(statErr) {
		t.Error("a partial file was left behind")
	}
}

func TestSourceTransportReadsTheProxyEnvironment(t *testing.T) {
	if newInputTransport().Proxy == nil {
		t.Error("the transport has no Proxy, so http_proxy and https_proxy are ignored")
	}
}

func TestResolveInputsTakesAnswersInDeclarationOrder(t *testing.T) {
	got, err := resolveInputs([]recipe.Input{
		{Name: "gtf", URL: "https://example.invalid/a"},
		{Name: "crx", Prompt: "first"},
		{Name: "idx", Prompt: "second"},
	}, nil, []string{"https://vendor.invalid/one", "https://vendor.invalid/two"})
	if err != nil {
		t.Fatal(err)
	}
	if got[0].URL != "https://example.invalid/a" {
		t.Errorf("a declared input was altered: %+v", got[0])
	}
	if got[1].URL != "https://vendor.invalid/one" || got[2].URL != "https://vendor.invalid/two" {
		t.Errorf("answers mapped wrongly: %+v", got)
	}
}

// An answer that names a file is taken as its absolute path, so a submitted job finds the same file. A directory is not a file.
func TestResolveInputsTakesTheAbsolutePathOfAFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "crx.tar.gz"), []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	ask := []recipe.Input{{Name: "crx", Prompt: "link or path"}}
	got, err := resolveInputs(ask, nil, []string{" crx.tar.gz "})
	if err != nil || got[0].URL != filepath.Join(dir, "crx.tar.gz") {
		t.Errorf("resolveInputs = %+v, %v; want the absolute path", got, err)
	}
	if _, err := resolveInputs(ask, nil, []string{dir}); err == nil {
		t.Error("a directory was accepted as a file")
	}
}

// A local file is copied into the input directory, and its digest is recorded like a download's.
func TestFetchSourcesCopiesALocalFile(t *testing.T) {
	src := filepath.Join(t.TempDir(), "crx.tar.gz")
	if err := os.WriteFile(src, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	got, _, err := fetchInputs(context.Background(), []recipe.Input{{Name: "crx", URL: src}}, dir)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("payload"))
	if len(got) != 1 || got[0].SHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("fetched = %+v, want the file's digest", got)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "crx", "crx.tar.gz")); err != nil || string(data) != "payload" {
		t.Errorf("copy = %q, %v", data, err)
	}
}

// --yes supplies empty answers. That must be a refusal, not a fetch of "".
// Neither refusal may echo the answer: a pasted link is a per-user secret.
func TestResolveInputsRefusesWithoutEchoingTheAnswer(t *testing.T) {
	ask := []recipe.Input{{Name: "crx", Prompt: "link"}}
	for _, tc := range []struct {
		name    string
		answers []string
	}{
		{"empty", []string{""}},
		{"none supplied", nil},
		{"not http", []string{"ftp://vendor.invalid/x?Signature=SECRET"}},
		{"no such file", []string{"/nonexistent/SECRET.tar.gz"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := resolveInputs(ask, nil, tc.answers)
			if err == nil {
				t.Fatal("accepted an unusable answer")
			}
			if strings.Contains(err.Error(), "SECRET") {
				t.Errorf("error echoed the answer: %v", err)
			}
		})
	}
}

// net/http puts the full request URL in its errors, and a pasted vendor link
// carries an auth token. A failed fetch must not print it.
func TestFetchErrorDoesNotLeakTheLink(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL + "/f?Signature=SECRET"
	srv.Close() // nothing listens now, so the dial fails

	_, _, err := fetchInputs(context.Background(),
		[]recipe.Input{{Name: "crx", URL: url}}, t.TempDir())
	if err == nil {
		t.Fatal("expected the fetch to fail")
	}
	if strings.Contains(err.Error(), "SECRET") {
		t.Errorf("error leaked the link: %v", err)
	}
}

func TestLinkMentionsVersionReadsSeparatorsAsOne(t *testing.T) {
	for _, tc := range []struct {
		link string
		want bool
	}{
		{"https://cf.example/cellranger-9.0.1.tar.gz", true},
		{"https://cf.example/cellranger_9_0_1.tar.gz", true},
		{"https://cf.example/cellranger-9-0-1.tar.gz", true},
		{"https://cf.example/cellranger-8.0.1.tar.gz", false},
		{"https://cf.example/download?token=abc", false},
	} {
		if got := linkMentionsVersion(tc.link, "9.0.1"); got != tc.want {
			t.Errorf("linkMentionsVersion(%q) = %v, want %v", tc.link, got, tc.want)
		}
	}
}

// A name whose last component is not a version has nothing to look for.
func TestVersionOfIgnoresWhatIsNotAVersion(t *testing.T) {
	for name, want := range map[string]string{
		"cellranger/9.0.1":                  "9.0.1",
		"grch38/star/2.7.11b/gencode49-101": "gencode49-101",
		"samtools":                          "",
		"grch38/genome/gencode":             "",
	} {
		if got := versionOf(name); got != want {
			t.Errorf("versionOf(%q) = %q, want %q", name, got, want)
		}
	}
}

// The warning names the artifact and version and never the link, which carries
// an auth token.
func TestVersionWarningDoesNotEchoTheLink(t *testing.T) {
	var out bytes.Buffer
	log := slog.New(slog.NewTextHandler(&out, nil))

	warnIfLinkLacksVersion(log, "cellranger/9.0.1", "https://cf.example/x?Signature=SECRET")
	if !strings.Contains(out.String(), "9.0.1") {
		t.Errorf("no warning for a link without the version: %q", out.String())
	}
	if strings.Contains(out.String(), "SECRET") {
		t.Errorf("the warning echoed the link: %q", out.String())
	}

	out.Reset()
	warnIfLinkLacksVersion(log, "cellranger/9.0.1", "https://cf.example/cellranger-9.0.1.tar.gz")
	if out.Len() != 0 {
		t.Errorf("warned about a link that names the version: %q", out.String())
	}
}
