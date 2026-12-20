// Package utils holds console output, file and permission helpers, downloads, tmp
// directory selection and the file lock shared by the rest of the tool.
package utils

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/fatih/color"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// DebugMode controls whether PrintDebug output is visible.
var DebugMode = false

// QuietMode controls whether verbose messages are suppressed (errors/warnings still shown)
var QuietMode = false

// YesMode controls whether to automatically answer yes to all prompts
var YesMode = false

// projectPrefix is the standard tag for all logs.
const projectPrefix = "CNT"

// ---------------------------------------------------------
// 1. Private Color Definitions
//    (We hide these so we don't use raw colors in logic)
// ---------------------------------------------------------

var (
	red    = color.New(color.FgRed).SprintFunc()
	green  = color.New(color.FgGreen).SprintFunc()
	yellow = color.New(color.FgYellow).SprintFunc()
	cyan   = color.New(color.FgCyan).SprintFunc()
	gray   = color.New(color.FgHiBlack).SprintFunc()
)

// Tags on stderr are colored by whether stderr is a terminal, whatever stdout is.
var (
	tagRed     = stderrColor(color.FgRed)
	tagGreen   = stderrColor(color.FgGreen)
	tagYellow  = stderrColor(color.FgYellow)
	tagMagenta = stderrColor(color.FgMagenta)
	tagCyan    = stderrColor(color.FgCyan)
	tagGray    = stderrColor(color.FgHiBlack)
)

// stderrColor colors text when stderr is a terminal, unless NO_COLOR is set or TERM is dumb.
func stderrColor(attr color.Attribute) func(a ...any) string {
	c := color.New(attr)
	if os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb" && term.IsTerminal(int(os.Stderr.Fd())) {
		c.EnableColor()
	} else {
		c.DisableColor()
	}
	return c.SprintFunc()
}

// ---------------------------------------------------------
// 2. Semantic Styles (The "Style..." API)
//    Use these for formatting specific types of data.
// ---------------------------------------------------------

// StyleError formats critical failure messages (Red).
func StyleError(msg string) string { return red(msg) }

// StyleSuccess formats success messages (Green).
func StyleSuccess(msg string) string { return green(msg) }

// StyleWarning formats non-critical warnings (Yellow).
func StyleWarning(msg string) string { return yellow(msg) }

// StyleDim formats secondary text a reader can skip (Gray).
func StyleDim(msg string) string { return gray(msg) }

// StyleTitle formats section headings (Cyan).
func StyleTitle(title string) string { return cyan(title) }

// StyleName formats names, identifiers, or keys (Yellow).
func StyleName(name string) string { return yellow(name) }

// ---------------------------------------------------------
// 3. Log Printers
//    High-level functions that print entire lines with tags.
// ---------------------------------------------------------

// PrintMessage prints a standard info message. → stderr
// Output: [CNT] Message...
func PrintMessage(format string, a ...any) {
	if QuietMode {
		return
	}
	msg := fmt.Sprintf(format, a...)
	fmt.Fprintf(os.Stderr, "[%s] %s\n", projectPrefix, msg)
}

// PrintRecord prints a message the user asked for, even in quiet mode. → stderr
// Output: [CNT] Message...
func PrintRecord(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "[%s] %s\n", projectPrefix, fmt.Sprintf(format, a...))
}

// PrintLink prints a link on a line of its own, with no prefix, color or trailing text. → stderr
// A terminal then finds the whole link, and a link that wraps stays one selection.
func PrintLink(link string) {
	if QuietMode {
		return
	}
	fmt.Fprintln(os.Stderr, link)
}

// PrintSuccess prints a success message with a Green prefix. → stderr
// Output: [CNT✓] Operation complete.
func PrintSuccess(format string, a ...any) {
	if QuietMode {
		return
	}
	msg := fmt.Sprintf(format, a...)
	fmt.Fprintf(os.Stderr, "%s %s\n", tagGreen("["+projectPrefix+"✓]"), msg)
}

// PrintError prints an error message with a Red prefix. → stderr
// Output: [CNT✗] Something failed.
func PrintError(format string, a ...any) {
	msg := fmt.Sprintf(format, a...)
	fmt.Fprintf(os.Stderr, "%s %s\n", tagRed("["+projectPrefix+"✗]"), msg)
}

// PrintWarning prints a warning with a Yellow prefix. → stderr
// Output: [CNT!] Disk is almost full.
func PrintWarning(format string, a ...any) {
	msg := fmt.Sprintf(format, a...)
	fmt.Fprintf(os.Stderr, "%s %s\n", tagYellow("["+projectPrefix+"!]"), msg)
}

// PrintHint prints a helpful hint with a Cyan prefix. → stderr
// Output: [CNT▶] Try running with --force.
func PrintHint(format string, a ...any) {
	if QuietMode {
		return
	}
	msg := fmt.Sprintf(format, a...)
	fmt.Fprintf(os.Stderr, "%s %s\n", tagCyan("["+projectPrefix+"▶]"), msg)
}

// PrintNote prints a note with a Magenta prefix. → stderr
// Output: [CNT◇] This might take a while.
func PrintNote(format string, a ...any) {
	if QuietMode {
		return
	}
	msg := fmt.Sprintf(format, a...)
	fmt.Fprintf(os.Stderr, "%s %s\n", tagMagenta("["+projectPrefix+"◇]"), msg)
}

// PrintDebug prints a debug message with a Gray prefix (only if DebugMode is true). → stderr
// Output: [CNT…] Executing: rm -rf /tmp/foo
func PrintDebug(format string, a ...any) {
	if DebugMode {
		msg := fmt.Sprintf(format, a...)
		fmt.Fprintf(os.Stderr, "%s %s\n", tagGray("["+projectPrefix+"…]"), msg)
	}
}

// ---------------------------------------------------------
// 4. Terminal Detection
// ---------------------------------------------------------

// IsInteractiveShell checks if stdout is connected to a TTY (interactive terminal).
// Returns true if the program is running in an interactive shell, false otherwise.
func IsInteractiveShell() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

// IsStdinPiped returns true if stdin is a pipe or redirected (not a TTY).
func IsStdinPiped() bool {
	fi, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice == 0
}

// ShouldAnswerYes checks if we should automatically answer yes to prompts
// Returns true if --yes flag is set, false otherwise
func ShouldAnswerYes() bool {
	return YesMode
}

// stdinReader buffers os.Stdin for the life of the process. It has to be shared:
// a fresh bufio.Reader per call reads ahead into its buffer and then discards it,
// so every line after the first is lost whenever stdin is a pipe rather than a
// TTY — which is how a scheduler job replays answers.
var (
	stdinReader     *bufio.Reader
	stdinReaderOnce sync.Once
)

// ReadLineContext reads a trimmed line from stdin, preserving case.
// Returns context.Canceled if ctx is done before input arrives, after ending the prompt's line on a terminal.
func ReadLineContext(ctx context.Context) (string, error) {
	line, _, err := readLineFrom(ctx, sharedStdin())
	return line, err
}

// ReadLeadingLines reads the lines at the start of stdin that keep accepts, and leaves the first line it refuses unread.
//   - It reads nothing when stdin holds no data yet, so an open pipe that stays silent does not block the caller.
func ReadLeadingLines(ctx context.Context, keep func(line string) bool) ([]string, error) {
	return leadingLinesFrom(ctx, os.Stdin, sharedStdin(), keep)
}

// leadingLinesFrom is ReadLeadingLines for the reader r, which buffers f.
func leadingLinesFrom(ctx context.Context, f *os.File, r *bufio.Reader, keep func(string) bool) ([]string, error) {
	if r.Buffered() == 0 && !hasInput(f) {
		return nil, nil
	}
	return readLeadingLines(ctx, r, keep)
}

// hasInput reports whether a read of f returns at once: data is waiting, or the input has ended.
// A poll that fails counts as ready, so the caller reads as it would without the check.
func hasInput(f *os.File) bool {
	fds := []unix.PollFd{{Fd: int32(f.Fd()), Events: unix.POLLIN}}
	for {
		n, err := unix.Poll(fds, 0)
		if err == unix.EINTR {
			continue
		}
		return err != nil || n > 0
	}
}

func readLeadingLines(ctx context.Context, r *bufio.Reader, keep func(string) bool) ([]string, error) {
	var out []string
	for {
		line, ok := peekLine(r)
		if !ok || !keep(strings.TrimSpace(line)) {
			return out, nil
		}
		text, _, err := readLineFrom(ctx, r)
		if err != nil {
			return nil, err
		}
		out = append(out, text)
	}
}

// peekLine is the next line of r without consuming it. ok is false at the end of input, or for a line longer than the buffer.
//   - It asks the source for more only when the buffered bytes hold no line end, so a line already buffered never waits for input.
func peekLine(r *bufio.Reader) (line string, ok bool) {
	for want := 1; ; want = r.Buffered() + 1 {
		buf, err := r.Peek(want)
		if err == nil {
			buf, _ = r.Peek(r.Buffered())
		}
		if i := bytes.IndexByte(buf, '\n'); i >= 0 {
			return string(buf[:i]), true
		}
		if err != nil {
			return string(buf), len(buf) > 0 && err == io.EOF
		}
		if r.Buffered() >= r.Size() {
			return "", false
		}
	}
}

func sharedStdin() *bufio.Reader {
	stdinReaderOnce.Do(func() { stdinReader = bufio.NewReader(os.Stdin) })
	return stdinReader
}

// readLineFrom reads a trimmed line from r. closed reports that the input ended
// before any character arrived, which is not the same as an empty line.
func readLineFrom(ctx context.Context, r *bufio.Reader) (line string, closed bool, err error) {
	type result struct {
		raw string
		err error
	}
	ch := make(chan result, 1)
	go func() {
		s, err := r.ReadString('\n')
		ch <- result{s, err}
	}()
	select {
	case <-ctx.Done():
		endCancelledPrompt()
		return "", false, ctx.Err()
	case res := <-ch:
		return strings.TrimSpace(res.raw), res.raw == "" && res.err != nil, nil
	}
}

// endCancelledPrompt ends the line a prompt left open when its read is cancelled, so a Ctrl-C leaves the cursor at the start of a line.
// Stdin that is not a terminal echoes no ^C, so it prints nothing.
func endCancelledPrompt() {
	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprintln(os.Stderr)
	}
}

// ConfirmDefaultYes is Confirm for a question whose default answer is yes.
//   - An empty line, y and yes agree.
//   - Input that has ended answers no, so a closed stdin never agrees by default.
func ConfirmDefaultYes(ctx context.Context, w io.Writer, prompt string) bool {
	return confirmDefaultYes(ctx, w, prompt, sharedStdin())
}

func confirmDefaultYes(ctx context.Context, w io.Writer, prompt string, r *bufio.Reader) bool {
	fmt.Fprint(w, prompt)
	choice, closed, err := readLineFrom(ctx, r)
	if err != nil {
		return false
	}
	if closed {
		fmt.Fprintln(w)
		return false
	}
	switch strings.ToLower(choice) {
	case "", "y", "yes":
		return true
	}
	return false
}

// Confirm writes prompt to w and reports whether the answer is y or yes. When
// reading stops, as on Ctrl-C, it answers no.
func Confirm(ctx context.Context, w io.Writer, prompt string) bool {
	fmt.Fprint(w, prompt)
	choice, err := ReadLineContext(ctx)
	if err != nil {
		return false
	}
	return choice == "y" || choice == "yes"
}
