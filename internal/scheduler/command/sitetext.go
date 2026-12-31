package command

import (
	"context"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"

	"github.com/condatainer/condatainer/internal/logging"
)

var shownSiteText sync.Map

// ShowSiteText shows what a submit command printed for a job it took, but the lines that usual matches, which every job gets.
//   - The text goes as it is to the writer of ctx, else to stderr. stdout holds the job IDs that scripts read.
//   - On stderr a text is shown once, since one command can submit many jobs.
func ShowSiteText(ctx context.Context, output []byte, usual *regexp.Regexp) {
	var kept []string
	for line := range strings.Lines(string(output)) {
		if line = strings.TrimRight(line, "\r\n"); !usual.MatchString(line) {
			kept = append(kept, line)
		}
	}
	text := strings.Trim(strings.Join(kept, "\n"), "\n")
	if strings.TrimSpace(text) == "" {
		return
	}
	w := logging.WriterFromCtx(ctx)
	if w == nil {
		if _, shown := shownSiteText.LoadOrStore(text, true); shown {
			return
		}
		w = os.Stderr
	}
	io.WriteString(w, text+"\n") //nolint:errcheck
}
