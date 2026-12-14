package build

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
)

// InputPath is where fetched #INPUT: inputs appear inside the container, each at
// InputPath/<name>/<file>.
//   - A script build binds them read-only: an input is recorded by its digest, so a recipe that edited one in place would leave the record describing bytes that are gone.
//   - A definition build copies them in, and removes the copies before packing.
const InputPath = "/cnt_input"

// inputEnvPrefix is how a recipe names a fetched input: $CNT_BUILD_INPUT_<name>.
const inputEnvPrefix = "CNT_BUILD_INPUT_"

// inputHeaderTimeout bounds waiting for a server to answer, not the transfer.
// A genome FASTA legitimately takes an hour; a server that has said nothing in
// two minutes is not going to.
const inputHeaderTimeout = 2 * time.Minute

// inputIdleTimeout is how long a transfer may go without a byte before it
// fails, so a connection that died silently does not hang the build. Not a
// bound on the transfer: a slow, steady download never trips it. A variable so
// a test can shorten it.
var inputIdleTimeout = 5 * time.Minute

var errInputStalled = errors.New("no data received")

// declaredInputs reads the #INPUT: lines this build will fetch, with template placeholders already substituted.
//   - Parsed from the embedded recipe rather than carried from resolution, for the reason recipeKeyArtifact exists: one spelling of the build's inputs.
//   - A second copy is a second answer waiting to disagree.
func (b *BuildObject) declaredInputs() ([]recipe.Input, error) {
	file, ok := b.spec.Source.RecipeFile()
	if !ok {
		return nil, nil
	}
	rec, err := recipe.Parse(meta.RecipeParseName(b.spec.Source.BuildType()), bytes.NewReader(file.Data))
	if bad, ok := notation.Embedded(err, "embedded recipe"); ok {
		return nil, fmt.Errorf("cannot read the recipe's inputs:\n%s", bad.Lines())
	}
	if err != nil {
		return nil, fmt.Errorf("cannot read the recipe's inputs: %w", err)
	}
	if len(b.spec.Source.Placeholders) > 0 {
		rec, err = recipe.Expand(rec, b.spec.Source.Placeholders)
		if err != nil {
			return nil, fmt.Errorf("cannot apply placeholders to the recipe's inputs: %w", err)
		}
	}
	return rec.InputsFor(runtime.GOARCH)
}

// fetchDeclaredInputs downloads what the recipe declared and records the digests on
// the spec, where the manifest and both key paths read them. It runs before identity
// is predicted, since input digests are part of it, and after the prebuilt check,
// which decides on equivalence and needs no input.
func (b *BuildObject) fetchDeclaredInputs(ctx context.Context) error {
	inputs, err := b.declaredInputs()
	if err != nil || len(inputs) == 0 {
		return err
	}
	inputs, err = resolveInputs(inputs, overridesOf(ctx), b.inputAnswers)
	if err != nil {
		return err
	}
	if err := ensureWorkspaceRoot(b); err != nil {
		return err
	}
	fetched, files, err := fetchInputs(ctx, inputs, b.inputDir())
	if err != nil {
		return err
	}
	b.spec.Source.Inputs, b.inputFiles = fetched, files
	return nil
}

// resolveInputs gives each input the source it is built from, the first that exists of:
//   - the override named for it,
//   - for an asked input, the next answer, taking answers in declaration order,
//   - the recipe's url=.
//
// An answer is an http or https link, or the path of a file that exists, made absolute.
//   - Anything else is refused, and the refusal does not echo it: an answered link is a per-user secret.
//   - --yes supplies empty answers, which is this refusal rather than a fetch of "".
func resolveInputs(inputs []recipe.Input, overrides map[string]string, answers []string) ([]recipe.Input, error) {
	out := make([]recipe.Input, len(inputs))
	next := 0
	for i, src := range inputs {
		out[i] = src
		if value, ok := overrides[src.Name]; ok {
			out[i].URL = value
			continue
		}
		if src.Prompt == "" {
			continue
		}
		if next >= len(answers) {
			return nil, fmt.Errorf("input %s needs a download link or the path of a file, but none was supplied", src.Name)
		}
		answer, err := checkSource(src.Name, answers[next])
		if err != nil {
			return nil, err
		}
		next++
		out[i].URL = answer
	}
	return out, nil
}

// isLink reports whether an answer is an http or https link.
func isLink(answer string) bool {
	return strings.HasPrefix(answer, "http://") || strings.HasPrefix(answer, "https://")
}

// localFile returns the absolute path of answer when it names a regular file, following a symlink.
func localFile(answer string) (string, bool) {
	if answer == "" {
		return "", false
	}
	path, err := filepath.Abs(answer)
	if err != nil {
		return "", false
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return path, true
}

// warnIfLinkLacksVersion flags a pasted link that never mentions the artifact's version, before a multi-gigabyte download rather than after it.
//   - A warning and never a refusal: vendor URL layouts change, some carry the version only inside a token, and nothing can tell a wrong link from an unfamiliar one.
//   - The link is not echoed, since it carries an auth token.
func warnIfLinkLacksVersion(log *slog.Logger, name, link string) {
	version := versionOf(name)
	if version == "" || linkMentionsVersion(link, version) {
		return
	}
	log.Warn(fmt.Sprintf("The answer does not mention version %s of %s; check it is the right file", version, name))
}

// versionOf is the last component of a name, or "" when that is not a version:
// a name with one component, or a last component holding no digit.
func versionOf(name string) string {
	i := strings.LastIndex(name, "/")
	if i < 0 {
		return ""
	}
	version := name[i+1:]
	if !strings.ContainsAny(version, "0123456789") {
		return ""
	}
	return version
}

// linkMentionsVersion reports whether link contains version, reading . _ and -
// as the same separator: 9.0.1, 9_0_1 and 9-0-1 are one version.
func linkMentionsVersion(link, version string) bool {
	norm := strings.NewReplacer("_", ".", "-", ".")
	return strings.Contains(norm.Replace(strings.ToLower(link)), norm.Replace(strings.ToLower(version)))
}

// inputDir is where fetched inputs are staged on the host, before they reach the container at InputPath.
func (b *BuildObject) inputDir() string { return filepath.Join(b.ws.Root, "inputs") }

// usableFileName is a file name an input may keep: no separator, space or quote, and not hidden or read as a flag.
var usableFileName = regexp.MustCompile(`^[A-Za-z0-9_+~][A-Za-z0-9._+~-]{0,199}$`)

// inputFileName is the name src's file is given: the last segment of the link's path, percent-decoded, or the base name of a local file.
//   - A query is not part of it.
//   - A name that is not usable is replaced by the input's own name.
func inputFileName(src recipe.Input) string {
	var file string
	if filepath.IsAbs(src.URL) {
		file = filepath.Base(src.URL)
	} else if link, err := url.Parse(src.URL); err == nil {
		escaped := link.EscapedPath()
		// An escape that does not decode gives "", which is unusable.
		file, _ = url.PathUnescape(escaped[strings.LastIndex(escaped, "/")+1:])
	}
	if !usableFileName.MatchString(file) {
		return src.Name
	}
	return file
}

// fetchInputs downloads every declared input to dir/<name>/<file>.
//   - It returns what arrived, in declaration order, and each input's file name.
//   - Inputs are fetched one at a time.
//   - There are rarely more than three, and concurrent transfers would put several progress readers on one terminal line.
func fetchInputs(ctx context.Context, inputs []recipe.Input, dir string) ([]meta.InputFile, map[string]string, error) {
	out := make([]meta.InputFile, 0, len(inputs))
	files := make(map[string]string, len(inputs))
	for _, src := range inputs {
		folder := filepath.Join(dir, src.Name)
		if err := utils.MkdirAllShared(folder); err != nil {
			return nil, nil, fmt.Errorf("cannot create input directory: %w", err)
		}
		files[src.Name] = inputFileName(src)
		sum, err := fetchInput(ctx, src, filepath.Join(folder, files[src.Name]))
		if err != nil {
			return nil, nil, err
		}
		out = append(out, meta.InputFile{Name: src.Name, SHA256: sum})
	}
	return out, files, nil
}

// fetchInput downloads one input to destPath, or copies it when an answer named a local file, and returns the SHA-256 of what arrived.
//   - A download that fails in a way that may pass is retried, and one that broke is continued.
//   - A local file is copied, not linked, so the build reads the bytes the digest was taken of.
func fetchInput(ctx context.Context, src recipe.Input, destPath string) (string, error) {
	if filepath.IsAbs(src.URL) {
		logging.FromContext(ctx).Info(fmt.Sprintf("Copying input %s from %s", src.Name, src.URL), "kind", "note")
		sum, err := copyHashed(ctx, src.URL, destPath, src.Name)
		if err != nil {
			return "", fmt.Errorf("cannot copy input %s from %s: %w", src.Name, src.URL, err)
		}
		logging.FromContext(ctx).Info("Input ready", "input", src.Name, "sha256", sum[:12])
		return sum, nil
	}
	logging.FromContext(ctx).Info(
		fmt.Sprintf("Fetching input %s from %s", src.Name, hostOf(src.URL)), "kind", "note")
	sum, err := downloadHashed(ctx, src.URL, destPath, src.Name)
	if err != nil {
		return "", fmt.Errorf("cannot fetch input %s from %s: %w", src.Name, hostOf(src.URL), err)
	}
	logging.FromContext(ctx).Info("Input ready", "input", src.Name, "sha256", sum[:12])
	return sum, nil
}

// inputProxy picks the proxy of a request, from the environment. A variable so a test can name one.
var inputProxy = http.ProxyFromEnvironment

// newInputTransport reads the proxy from the environment: a compute node with
// no route out reaches the internet through the tunnel that sets http_proxy and
// https_proxy, and a bare Transport ignores both. Compression is off so the
// bytes saved are the bytes the server sent, even for a .gz labelled
// Content-Encoding: gzip.
//   - A proxy that answers a CONNECT with a failure is reported by its status, as a server's is, so a 502 from a proxy whose own connection out failed is retried.
func newInputTransport() *http.Transport {
	return &http.Transport{
		Proxy:                 inputProxy,
		DisableCompression:    true,
		ResponseHeaderTimeout: inputHeaderTimeout,
		OnProxyConnectResponse: func(_ context.Context, _ *url.URL, _ *http.Request, res *http.Response) error {
			if res.StatusCode/100 == 2 {
				return nil
			}
			return fmt.Errorf("the proxy answered %w", statusError(res))
		},
	}
}

// withoutURL drops the request URL from a transport error. net/http embeds it,
// and an answered link carries an auth token that must reach no log or error;
// the host is already named by the caller.
func withoutURL(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err
	}
	return err
}

// downloadHashed streams url to destPath, hashing on the way past, and returns the hex SHA-256.
//   - A short read fails rather than being recorded: the digest of a truncated file is a valid digest, so it would turn a dropped connection into a permanent identity.
//   - A failure that may pass is tried again, and a transfer that broke continues where it stopped when the server can.
//   - A .part file of an earlier run is never continued.
func downloadHashed(ctx context.Context, url, destPath, label string) (string, error) {
	d := &download{url: url, part: destPath + ".part", label: label, total: -1}
	os.Remove(d.part) //nolint:errcheck — a leftover of an earlier run
	defer d.close()
	log := logging.FromContext(ctx)
	err := retry(ctx, func() (bool, error) { return d.attempt(ctx) }, func(r retrying) {
		if r.Progressed {
			log.Warn(fmt.Sprintf("Fetching input %s from %s broke at %s (%v); %s in %s", label, hostOf(url),
				units.FormatSize(d.size), r.Err, d.continuing(), r.Wait.Round(time.Second)))
			return
		}
		log.Warn(fmt.Sprintf("Fetching input %s from %s failed (%v); retrying in %s, %d of %d", label, hostOf(url),
			r.Err, r.Wait.Round(time.Second), r.Retry, r.Of))
	})
	if err != nil {
		os.Remove(d.part) //nolint:errcheck — the partial is being discarded anyway
		return "", err
	}
	if err := d.finish(destPath); err != nil {
		os.Remove(d.part) //nolint:errcheck
		return "", err
	}
	return hex.EncodeToString(d.digest.Sum(nil)), nil
}

// download is one input's transfer across the attempts of a fetch.
//   - The .part file and the digest always hold the same size bytes, so an attempt that broke leaves a prefix that is hashed.
//   - validator is what a continued request names in If-Range, so a file the server changed is never joined to the old bytes.
type download struct {
	url, part, label string
	file             *os.File
	digest           hash.Hash
	size             int64
	total            int64 // the whole file's length, or -1 when unknown
	validator        string
}

// reset empties the .part file and the digest, for a transfer that starts from byte 0.
func (d *download) reset() error {
	d.size, d.total, d.validator, d.digest = 0, -1, "", sha256.New()
	if d.file == nil {
		file, err := utils.CreateFileWritable(d.part)
		d.file = file
		return err
	}
	if err := d.file.Truncate(0); err != nil {
		return err
	}
	_, err := d.file.Seek(0, io.SeekStart)
	return err
}

// canContinue reports whether the next attempt may ask for the rest.
func (d *download) canContinue() bool { return d.size > 0 && d.validator != "" }

// continuing says what the next attempt does with the bytes held.
func (d *download) continuing() string {
	if d.canContinue() {
		return "resuming"
	}
	return "starting over"
}

// Write adds p to the .part file and the digest.
func (d *download) Write(p []byte) (int, error) {
	n, err := d.file.Write(p)
	d.digest.Write(p[:n])
	d.size += int64(n)
	return n, err
}

// close closes the .part file.
func (d *download) close() {
	if d.file != nil {
		d.file.Close() //nolint:errcheck — finish reports the close that matters
	}
}

// finish closes the .part file and moves it to destPath. A shared filesystem reports a failed write at close.
func (d *download) finish(destPath string) error {
	err := d.file.Close()
	d.file = nil
	if err != nil {
		return err
	}
	if err := os.Rename(d.part, destPath); err != nil {
		return err
	}
	utils.ShareWithParentGroup(destPath)
	return nil
}

// attempt is one try of the transfer, and reports whether it got a body byte.
//   - It asks for the rest of the file when it holds a prefix and has a validator for it. Any other answer than the rest starts from byte 0.
func (d *download) attempt(ctx context.Context) (progressed bool, err error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	idle := time.AfterFunc(inputIdleTimeout, func() { cancel(errInputStalled) })
	defer idle.Stop()

	transport := newInputTransport()
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}

	held := d.size // progress is getting past what an earlier attempt already held
	resume := d.canContinue()
	if !resume || d.file == nil {
		if err := d.reset(); err != nil {
			return false, err
		}
		resume = false
	}
	resp, err := d.request(ctx, client, resume)
	if err != nil {
		return false, stalledOr(ctx, withoutURL(err))
	}
	if resume && !d.continues(resp) {
		// A 200 is the whole file, which the body below replaces the prefix with. Any other answer is asked again without a range.
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			if resp, err = d.request(ctx, client, false); err != nil {
				return false, stalledOr(ctx, withoutURL(err))
			}
		}
		if err := d.reset(); err != nil {
			resp.Body.Close()
			return false, err
		}
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusPartialContent && d.size > 0:
	case resp.StatusCode == http.StatusOK:
		d.total, d.validator = resp.ContentLength, validatorOf(resp)
	default:
		return false, statusError(resp)
	}

	from := d.size
	body := &idleReader{r: resp.Body, timer: idle}
	_, err = io.Copy(d, newInputProgress(ctx, "Downloading", d.label, d.total, from, body))
	progressed = d.size > held
	if err = stalledOr(ctx, err); err == nil && d.total >= 0 && d.size != d.total {
		err = fmt.Errorf("%w: received %d bytes, expected %d", errShortBody, d.size, d.total)
	}
	return progressed, err
}

// request sends the GET of one attempt, for the rest of the file when resume is set.
func (d *download) request(ctx context.Context, client *http.Client, resume bool) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.url, nil)
	if err != nil {
		return nil, err
	}
	if resume {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", d.size))
		req.Header.Set("If-Range", d.validator)
	}
	return client.Do(req)
}

// continues reports whether resp is the rest of the file from d.size, and takes the file's total length from it.
func (d *download) continues(resp *http.Response) bool {
	if resp.StatusCode != http.StatusPartialContent {
		return false
	}
	var from, to, total int64
	if n, _ := fmt.Sscanf(resp.Header.Get("Content-Range"), "bytes %d-%d/%d", &from, &to, &total); n == 3 && from == d.size {
		d.total = total
		return true
	}
	if n, _ := fmt.Sscanf(resp.Header.Get("Content-Range"), "bytes %d-%d/*", &from, &to); n == 2 && from == d.size {
		d.total = -1
		return true
	}
	return false
}

// validatorOf is what names this version of the file in If-Range: a strong ETag, else Last-Modified, else "".
func validatorOf(resp *http.Response) string {
	if etag := resp.Header.Get("ETag"); etag != "" && !strings.HasPrefix(etag, "W/") {
		return etag
	}
	return resp.Header.Get("Last-Modified")
}

// copyHashed copies the local file at path to destPath, hashing on the way past, and returns the hex SHA-256.
func copyHashed(ctx context.Context, path, destPath, label string) (string, error) {
	src, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil {
		return "", err
	}
	return writeHashed(newInputProgress(ctx, "Copying", label, info.Size(), 0, src), info.Size(), destPath)
}

// writeHashed writes r to destPath through a .part file, hashing on the way past, and returns the hex SHA-256.
//   - A count other than a known total fails, so a short read is never recorded.
func writeHashed(r io.Reader, total int64, destPath string) (string, error) {
	tmpPath := destPath + ".part"
	file, err := utils.CreateFileWritable(tmpPath)
	if err != nil {
		return "", err
	}

	digest := sha256.New()
	written, err := io.Copy(io.MultiWriter(file, digest), r)
	closeErr := file.Close()
	if err == nil {
		err = closeErr
	}
	if err == nil && total >= 0 && written != total {
		err = fmt.Errorf("received %d bytes, expected %d", written, total)
	}
	if err != nil {
		os.Remove(tmpPath) //nolint:errcheck — the partial is being discarded anyway
		return "", err
	}

	if err := os.Rename(tmpPath, destPath); err != nil {
		os.Remove(tmpPath) //nolint:errcheck
		return "", err
	}
	utils.ShareWithParentGroup(destPath)
	return hex.EncodeToString(digest.Sum(nil)), nil
}

// idleReader restarts the idle timer whenever bytes arrive.
type idleReader struct {
	r     io.Reader
	timer *time.Timer
}

func (i *idleReader) Read(b []byte) (int, error) {
	n, err := i.r.Read(b)
	if n > 0 {
		i.timer.Reset(inputIdleTimeout)
	}
	return n, err
}

// stalledOr names an idle timeout as such, and otherwise returns err.
func stalledOr(ctx context.Context, err error) error {
	if err != nil && errors.Is(context.Cause(ctx), errInputStalled) {
		return fmt.Errorf("%w for %s", errInputStalled, inputIdleTimeout)
	}
	return err
}

// Report every inputProgressStep bytes or inputProgressInterval, whichever
// comes first, matching what a registry pull draws.
const (
	inputProgressStep     = int64(64 << 20)
	inputProgressInterval = 2 * time.Second
)

// inputProgress counts one input's bytes onto the interactive progress line.
// No lock: inputs are fetched one at a time and io.Copy reads on one goroutine.
type inputProgress struct {
	log        *slog.Logger
	verb       string // what the line says is happening: Downloading or Copying
	label      string
	total      int64
	reader     io.Reader
	done       int64
	base       int64 // what was held before this attempt
	nextReport int64
	lastReport time.Time
	lastDone   int64
	start      time.Time
}

// newInputProgress counts r onto the progress line, from bytes already held.
func newInputProgress(ctx context.Context, verb, label string, total, from int64, r io.Reader) io.Reader {
	return &inputProgress{
		log: logging.FromContext(ctx), verb: verb, label: label, total: total, reader: r,
		done: from, base: from, lastDone: from,
		nextReport: from + inputProgressStep, lastReport: time.Now(), start: time.Now(),
	}
}

func (p *inputProgress) Read(b []byte) (int, error) {
	n, err := p.reader.Read(b)
	if n > 0 {
		p.done += int64(n)
		now := time.Now()
		if p.done >= p.nextReport || now.Sub(p.lastReport) >= inputProgressInterval {
			p.report(false)
			p.nextReport, p.lastReport, p.lastDone = p.done+inputProgressStep, now, p.done
		}
	}
	if err == io.EOF {
		p.report(true)
	}
	return n, err
}

// report draws one line: what has arrived, out of what the server advertised,
// and the speed since the previous line (the average, on the last one). A server
// that advertised no length reports no total.
func (p *inputProgress) report(final bool) {
	if p.log == nil {
		return
	}
	args := []any{"kind", "progress", "done", units.FormatSize(p.done)}
	if p.total >= 0 {
		args = append(args, "total", units.FormatSize(p.total))
	}
	bytes, since := p.done-p.lastDone, p.lastReport
	if final {
		bytes, since = p.done-p.base, p.start
	}
	if speed, ok := units.FormatSpeed(bytes, time.Since(since)); ok {
		args = append(args, "speed", speed)
	}
	args = append(args, "final", final, "last", final)
	p.log.Info(p.verb+" "+p.label, args...)
}

// inputEnvFor renders the $CNT_BUILD_INPUT_<name> settings a recipe body reads, from
// what actually arrived rather than what was declared — a name reaches the
// recipe only once there is a file behind it.
func inputEnvFor(fetched []meta.InputFile, files map[string]string) []string {
	out := make([]string, 0, len(fetched))
	for _, f := range fetched {
		out = append(out, inputEnvPrefix+f.Name+"="+path.Join(InputPath, f.Name, files[f.Name]))
	}
	return out
}

// hostOf renders a URL for a log line: the host alone. A vendor download link
// carries an auth token in its query, and nothing that reaches a log, a manifest
// or a key may hold one.
func hostOf(rawURL string) string {
	rest := rawURL
	if _, after, ok := strings.Cut(rest, "://"); ok {
		rest = after
	}
	if host, _, ok := strings.Cut(rest, "/"); ok {
		return host
	}
	return rest
}
