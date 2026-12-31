// Package directive reads and writes the option lines a script holds for its scheduler.
package directive

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
)

// Lines collects the directives of a script.
type Lines []string

func (d *Lines) Add(format string, args ...any) {
	*d = append(*d, fmt.Sprintf(format, args...))
}

// Warn logs a parser diagnostic warning, except in a job.
func Warn(format string, args ...any) {
	if !jobenv.IsInsideJob() {
		slog.Default().Warn(fmt.Sprintf(format, args...))
	}
}

// ReadLines opens a file and returns all its lines.
func ReadLines(path string) ([]string, error) {
	file, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w: %s", model.ErrScriptNotFound, path)
		}
		return nil, err
	}
	defer file.Close()
	return ScanLines(file)
}

// ScanLines returns the lines of a script, without their endings. A line may have any length, since a script can hold a payload.
func ScanLines(r io.Reader) ([]string, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("error reading script: %w", err)
	}
	var lines []string
	for line := range strings.Lines(string(data)) {
		lines = append(lines, strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r"))
	}
	return lines, nil
}

// Split splits the text of a directive into its options, since a scheduler reads several from one line.
//   - An option starts at a "-" and a letter after a space, outside quotes. Other words stay with the option before them.
//   - A value after a tab or several spaces is written after one space.
//   - attached matches a short option with its value joined to it, such as "-c8", which becomes "-c 8".
func Split(text string, attached *regexp.Regexp) []string {
	var options []string
	var quote byte
	start := 0
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case c == '\\':
			i++
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case (c == ' ' || c == '\t') && startsOption(text[i+1:]):
			options = append(options, text[start:i])
			start = i + 1
		}
	}
	options = append(options, text[start:])

	var out []string
	for _, option := range options {
		option = strings.TrimSpace(option)
		if option == "" {
			continue
		}
		if attached.MatchString(option) {
			option = option[:2] + " " + option[2:]
		}
		if i := strings.IndexAny(option, " \t="); i > 0 && option[i] != '=' && option[0] == '-' {
			option = option[:i] + " " + strings.TrimSpace(option[i:])
		}
		out = append(out, option)
	}
	return out
}

// startsOption reports whether text starts with "-x" or "--x", x a letter, so a negative number does not.
func startsOption(text string) bool {
	name := strings.TrimPrefix(strings.TrimPrefix(text, "-"), "-")
	return len(name) < len(text) && name != "" && unicode.IsLetter(rune(name[0]))
}

// Has reports whether one of flags sets any of the prefixes.
func Has(flags []string, prefixes ...string) bool {
	return slices.ContainsFunc(flags, func(flag string) bool { return Matches(flag, prefixes...) })
}

// HeaderLines returns the header block of a script: the lines a scheduler reads directives from.
//   - A directive after the first command is ignored and warned about, as the scheduler ignores it.
func HeaderLines(path string, lines []string, extract func([]string) []string) []string {
	end := notation.HeaderEnd(lines)
	var ignored []utils.IgnoredLine
	for i := end; i < len(lines); i++ {
		if len(extract([]string{lines[i]})) > 0 {
			ignored = append(ignored, utils.AfterHeader(i+1, "a scheduler directive"))
		}
	}
	utils.WarnIgnoredLines(path, ignored)
	return lines[:end]
}

// Parse is the two-stage pipeline behind each scheduler's parser.
//   - Stage 1, rcParser (job control), is critical. An error stops it, and its fields never reach RemainingFlags.
//   - Stage 2, rsParser (geometry), is best effort. A failure leaves Spec nil and its reason in SpecErr.
//   - Unconsumed directives go to RemainingFlags. RawFlags keeps every directive.
//   - NativeResources is true when a directive set a resource, or the resource directives did not parse.
func Parse(
	scriptPath string,
	lines []string,
	extractor func([]string) []string,
	rcParser func([]string) (model.RuntimeConfig, []string, error),
	rsParser func([]string) (*model.ResourceSpec, []string, error),
) (*model.ScriptSpecs, error) {
	directives := extractor(lines)

	rc, unconsumed, err := rcParser(directives)
	if err != nil {
		return nil, err // Critical: RuntimeConfig parse failure stops everything
	}

	rs, remaining, specErr := rsParser(unconsumed)

	return &model.ScriptSpecs{
		ScriptPath:      scriptPath,
		Spec:            rs,
		SpecErr:         specErr,
		Control:         rc,
		HasDirectives:   len(directives) > 0,
		NativeResources: rs == nil || !slices.Equal(remaining, unconsumed),
		RawFlags:        directives,
		RemainingFlags:  remaining,
	}, nil
}

// ValueError is the error for a directive whose value does not parse.
func ValueError(flag string, err error) error {
	if num, ok := err.(*strconv.NumError); ok {
		err = num.Err
		if err == strconv.ErrSyntax {
			err = errors.New("not a whole number")
		}
	}
	return fmt.Errorf("%s: %w", flag, err)
}

// Value extracts the value from a CLI flag, trying each prefix in order.
//   - Handles "prefix=value" and "prefix value" (space-separated) forms.
//   - Returns ("", false) if no prefix matches.
func Value(flag string, prefixes ...string) (string, bool) {
	for _, prefix := range prefixes {
		if v, ok := strings.CutPrefix(flag, prefix+"="); ok {
			return v, true
		}
		if v, ok := strings.CutPrefix(flag, prefix+" "); ok {
			return strings.TrimSpace(v), true
		}
	}
	return "", false
}

// Matches reports whether flag matches any prefix in "prefix=…" or "prefix …" form.
// Intended for use in switch case expressions.
func Matches(flag string, prefixes ...string) bool {
	_, ok := Value(flag, prefixes...)
	return ok
}

// Scan extracts a value from a CLI flag and writes it into *dest using the provided parser.
//   - Generic base — works for any type (int, int64, time.Duration, *GpuSpec, …).
//   - Returns (false, nil) when no prefix matches; (true, err) on parse failure.
func Scan[T any](flag string, dest *T, parser func(string) (T, error), prefixes ...string) (bool, error) {
	v, ok := Value(flag, prefixes...)
	if !ok {
		return false, nil
	}
	result, err := parser(v)
	if err == nil {
		*dest = result
	}
	return true, err
}

// ScanInt is a convenience wrapper for Scan using strconv.Atoi.
func ScanInt(flag string, dest *int, prefixes ...string) (bool, error) {
	return Scan(flag, dest, strconv.Atoi, prefixes...)
}

// AbsPath returns the absolute form of path. If path is already absolute or
// filepath.Abs fails, it returns path unchanged.
func AbsPath(path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}

// ParseMemoryMB reads a memory a scheduler wrote, such as "8G", "1024M" or "512K", in MB.
//   - A bare number is MB, as in a scheduler's own directives and output. What a person types is read by units.ParseSizeInput.
//   - An error wraps ErrInvalidMemoryFormat.
func ParseMemoryMB(memStr string) (int64, error) {
	mb, err := units.ParseMemoryMBWithDefault(memStr, "MB")
	if err != nil {
		return 0, fmt.Errorf("%w: %s", model.ErrInvalidMemoryFormat, memStr)
	}
	return mb, nil
}

// StripComment removes an inline comment: everything from the first '#' outside quotes and not escaped.
// Returns the trimmed string without the comment.
func StripComment(s string) string {
	var quote byte
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\':
			i++
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '#':
			return strings.TrimSpace(s[:i])
		}
	}
	return strings.TrimSpace(s)
}

// Quote writes a path for a directive line, in double quotes when the line would otherwise split or cut it.
//   - A path with no space, quote, backslash or '#' is written as it is.
func Quote(path string) string {
	if !strings.ContainsAny(path, " \"'\\#") {
		return path
	}
	return `"` + Escape.Replace(path) + `"`
}

// Escape writes text for between double quotes on a directive line.
var Escape = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

// Unquote reads a path from a directive line: quotes group, and a backslash keeps the character after it.
func Unquote(value string) string {
	var b strings.Builder
	var quote byte
	for i := 0; i < len(value); i++ {
		switch c := value[i]; {
		case c == '\\' && i+1 < len(value):
			i++
			b.WriteByte(value[i])
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '"' || c == '\''):
			quote = c
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}
