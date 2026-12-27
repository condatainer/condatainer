package registry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/condatainer/condatainer/internal/logging"
	"github.com/condatainer/condatainer/internal/utils/units"
)

// When a transfer is worth narrating. Below progressMinSize a blob is gone
// before a first report would help; above it, report every progressStep bytes or
// every progressInterval, whichever comes first — the timer is what distinguishes
// a slow link from a stalled one.
const (
	progressMinSize  = int64(4 << 20)
	progressStep     = int64(64 << 20)
	progressInterval = 2 * time.Second
)

// What a mutation does, as its messages name it. verbPublish covers the small
// writes that finish a push — manifest, index, tags — which move no payload and
// so are never narrated by byte count.
const (
	verbUpload   = "upload"
	verbDownload = "download"
	verbPublish  = "publish"
	verbRemove   = "removal"
	verbList     = "listing"
)

// What a progress line says is happening.
const (
	uploading   = "Uploading"
	downloading = "Downloading"
)

// downloadProgress narrates a whole artifact rather than one layer at a time.
//
// Layers arrive concurrently into their own ranges of one file, so there is no
// "current layer" to name. Push reports per layer because one upload is in
// flight at a time and a retry names it.
type downloadProgress struct {
	log   *slog.Logger
	total int64

	mu         sync.Mutex
	done       int64
	nextReport int64
	lastReport time.Time
	finished   bool

	// start is the first byte. sampleAt and sampleDone are the last report, the
	// point a running speed is measured from.
	start      time.Time
	sampleAt   time.Time
	sampleDone int64
}

func newDownloadProgress(ctx context.Context, total int64) *downloadProgress {
	return &downloadProgress{log: logging.FromContext(ctx), total: total}
}

// attempt returns a reader that counts one transfer's bytes into the artifact's
// total. One per attempt: a layer that is retried rewrites its own range from
// the start, so what an abandoned attempt transferred is not progress.
func (d *downloadProgress) attempt(r io.Reader) io.Reader {
	return &countingReader{parent: d, reader: r}
}

// advance adds n bytes and reports on the usual cadence.
func (d *downloadProgress) advance(n int) {
	d.mu.Lock()
	d.done += int64(n)
	now := time.Now()
	if d.nextReport == 0 {
		d.nextReport, d.lastReport = progressStep, now
		d.start, d.sampleAt = now, now
	}
	due := d.done >= d.nextReport || now.Sub(d.lastReport) >= progressInterval
	if due {
		d.nextReport, d.lastReport = d.done+progressStep, now
	}
	d.mu.Unlock()

	if due {
		d.report(false)
	}
}

// withdraw removes the bytes an abandoned attempt contributed, so a retried
// layer does not leave the artifact reading as more complete than it is.
func (d *downloadProgress) withdraw(n int64) {
	d.mu.Lock()
	d.done -= n
	if d.done < 0 {
		d.done = 0
	}
	d.mu.Unlock()
}

// interrupted reports how far a cancelled transfer got, and ends the progress
// line. Without it the last drawn line, with the terminal's "^C" on the end, is
// the whole account of what happened. It reports whether it said anything.
func (d *downloadProgress) interrupted() bool {
	d.mu.Lock()
	already, done := d.finished, d.done
	d.finished = true
	d.mu.Unlock()
	if already || d.log == nil {
		return false
	}
	d.log.Warn(fmt.Sprintf("Download cancelled at %s of %s", units.FormatSize(done), units.FormatSize(d.total)))
	return true
}

// finish reports completion once, whatever the last layer's size was: the final
// record is what ends the interactive progress line.
func (d *downloadProgress) finish() {
	d.mu.Lock()
	already := d.finished
	d.finished = true
	d.mu.Unlock()
	if !already {
		d.report(true)
	}
}

func (d *downloadProgress) report(final bool) {
	if d.log == nil {
		return
	}
	d.mu.Lock()
	done, now := d.done, time.Now()
	from, since := d.sampleDone, d.sampleAt
	if final {
		from, since = 0, d.start
	}
	d.sampleAt, d.sampleDone = now, done
	d.mu.Unlock()

	attrs := []any{"kind", "progress", "done", units.FormatSize(done), "total", units.FormatSize(d.total)}
	if speed, ok := units.FormatSpeed(done-from, now.Sub(since)); ok && !since.IsZero() {
		attrs = append(attrs, "speed", speed)
	}
	d.log.Info(downloading, append(attrs, "final", final, "last", final)...)
}

// countingReader counts one attempt's bytes into the artifact's total, and gives
// them back if the attempt fails. A cancelled one keeps them: nothing retries it,
// and they are how far the transfer got.
type countingReader struct {
	parent *downloadProgress
	reader io.Reader
	read   int64
}

func (r *countingReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	if n > 0 {
		r.read += int64(n)
		r.parent.advance(n)
	}
	if err != nil && err != io.EOF && !errors.Is(err, context.Canceled) {
		r.parent.withdraw(r.read)
		r.read = 0
	}
	return n, err
}

// progressReader counts bytes on their way through and reports periodically. It
// is read by one goroutine — whichever is draining it — so it holds no lock;
// concurrent transfers stay separate because each has its own reader and slog
// handlers are safe to share.
type progressReader struct {
	reader     io.Reader
	log        *slog.Logger
	doing      string
	total      int64
	done       int64
	nextReport int64
	lastReport time.Time
	finished   bool
	layer      int
	layers     int

	// start is the first byte. sampleAt and sampleDone are the last report, the
	// point a running speed is measured from.
	start      time.Time
	sampleAt   time.Time
	sampleDone int64
}

func newProgressReader(ctx context.Context, r io.Reader, total int64, doing string) *progressReader {
	return &progressReader{reader: r, log: logging.FromContext(ctx), doing: doing, total: total}
}

func newLayerProgressReader(ctx context.Context, r io.Reader, total int64, doing string, layer, layers int) *progressReader {
	reader := newProgressReader(ctx, r, total, doing)
	reader.layer, reader.layers = layer, layers
	return reader
}

func (r *progressReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	r.done += int64(n)

	now := time.Now()
	if r.nextReport == 0 {
		r.nextReport = progressStep
		r.lastReport = now
		r.start, r.sampleAt = now, now
	}
	if r.done >= r.nextReport || now.Sub(r.lastReport) >= progressInterval {
		r.report(false)
		r.nextReport = r.done + progressStep
		r.lastReport = now
	}
	if err == io.EOF {
		r.finish()
	}
	return n, err
}

// finish reports completion once, however many times it is called: the reader
// hits EOF and the caller reports success independently, and only one of the two
// is guaranteed to happen.
func (r *progressReader) finish() {
	if r.finished {
		return
	}
	r.finished = true
	r.report(true)
}

func (r *progressReader) report(final bool) {
	if r.log == nil {
		return
	}
	attrs := []any{"kind", "progress", "done", units.FormatSize(r.done), "total", units.FormatSize(r.total)}
	now := time.Now()
	from, since := r.sampleDone, r.sampleAt
	if final {
		from, since = 0, r.start
	}
	r.sampleAt, r.sampleDone = now, r.done
	if speed, ok := units.FormatSpeed(r.done-from, now.Sub(since)); ok && !since.IsZero() {
		attrs = append(attrs, "speed", speed)
	}
	if r.layers > 0 {
		attrs = append(attrs, "layer", fmt.Sprintf("%d/%d", r.layer, r.layers))
	}
	attrs = append(attrs, "final", final, "last", r.layers == 0 || r.layer == r.layers)
	r.log.Info(r.doing, attrs...)
}
