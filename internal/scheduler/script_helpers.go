package scheduler

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"log/slog"

	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
)

// logParseWarning logs a parser diagnostic warning, except in a job.
func logParseWarning(format string, args ...any) {
	if !IsInsideJob() {
		slog.Default().Warn(fmt.Sprintf(format, args...))
	}
}

// readFileLines opens a file and returns all its lines.
func readFileLines(path string) ([]string, error) {
	file, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w: %s", ErrScriptNotFound, path)
		}
		return nil, err
	}
	defer file.Close()
	return scanLines(file)
}

// scanLines returns the lines of a script, without their endings. A line may have any length, since a script can hold a payload.
func scanLines(r io.Reader) ([]string, error) {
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

// splitDirective splits the text of a directive into its options, since a scheduler reads several from one line.
//   - An option starts at a "-" and a letter after a space, outside quotes. Other words stay with the option before them.
//   - A value after a tab or several spaces is written after one space.
//   - attached matches a short option with its value joined to it, such as "-c8", which becomes "-c 8".
func splitDirective(text string, attached *regexp.Regexp) []string {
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

// hasFlag reports whether one of flags sets any of the prefixes.
func hasFlag(flags []string, prefixes ...string) bool {
	return slices.ContainsFunc(flags, func(flag string) bool { return flagMatches(flag, prefixes...) })
}

// headerLines returns the header block of a script: the lines a scheduler reads directives from.
//   - A directive after the first command is ignored and warned about, as the scheduler ignores it.
func headerLines(path string, lines []string, extract func([]string) []string) []string {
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

// parseScript is the two-stage pipeline behind each scheduler's parser.
//   - Stage 1, parseRuntimeConfig (job control), is critical. An error stops it, and its fields never reach RemainingFlags.
//   - Stage 2, parseResourceSpec (geometry), is best effort. A failure leaves Spec nil and its reason in SpecErr.
//   - Unconsumed directives go to RemainingFlags. RawFlags keeps every directive.
//   - NativeResources is true when a directive set a resource, or the resource directives did not parse.
func parseScript(
	scriptPath string,
	lines []string,
	extractor func([]string) []string,
	rcParser func([]string) (RuntimeConfig, []string, error),
	rsParser func([]string) (*ResourceSpec, []string, error),
) (*ScriptSpecs, error) {
	directives := extractor(lines)

	rc, unconsumed, err := rcParser(directives)
	if err != nil {
		return nil, err // Critical: RuntimeConfig parse failure stops everything
	}

	rs, remaining, specErr := rsParser(unconsumed)

	return &ScriptSpecs{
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

// directiveError is the error for a directive whose value does not parse.
func directiveError(flag string, err error) error {
	if num, ok := err.(*strconv.NumError); ok {
		err = num.Err
		if err == strconv.ErrSyntax {
			err = errors.New("not a whole number")
		}
	}
	return fmt.Errorf("%s: %w", flag, err)
}

// flagValue extracts the value from a CLI flag, trying each prefix in order.
//   - Handles "prefix=value" and "prefix value" (space-separated) forms.
//   - Returns ("", false) if no prefix matches.
func flagValue(flag string, prefixes ...string) (string, bool) {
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

// flagMatches reports whether flag matches any prefix in "prefix=…" or "prefix …" form.
// Intended for use in switch case expressions.
func flagMatches(flag string, prefixes ...string) bool {
	_, ok := flagValue(flag, prefixes...)
	return ok
}

// flagScan extracts a value from a CLI flag and writes it into *dest using the provided parser.
//   - Generic base — works for any type (int, int64, time.Duration, *GpuSpec, …).
//   - Returns (false, nil) when no prefix matches; (true, err) on parse failure.
func flagScan[T any](flag string, dest *T, parser func(string) (T, error), prefixes ...string) (bool, error) {
	v, ok := flagValue(flag, prefixes...)
	if !ok {
		return false, nil
	}
	result, err := parser(v)
	if err == nil {
		*dest = result
	}
	return true, err
}

// flagScanInt is a convenience wrapper for flagScan using strconv.Atoi.
func flagScanInt(flag string, dest *int, prefixes ...string) (bool, error) {
	return flagScan(flag, dest, strconv.Atoi, prefixes...)
}

// safeJobName converts a job name to a filesystem-safe string by replacing "/" with "--".
func safeJobName(name string) string {
	return strings.ReplaceAll(name, "/", "--")
}

// absPath returns the absolute form of path. If path is already absolute or
// filepath.Abs fails, it returns path unchanged.
func absPath(path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}

// arrayFileRef names the --array file in text the job's shell expands.
const arrayFileRef = "$_ARRAY_FILE"

// ArrayArgs is the arguments of an array task, one shell word each, in a command the job script runs.
const ArrayArgs = `"${_ARRAY_ARGV[@]}"`

// SplitArrayLine splits a line of an --array file into arguments, as the job script does.
//   - Single- and double-quoted strings are kept as one argument, without the quotes.
//   - Unquoted spaces and tabs separate arguments. Nothing else is special, so $ and * stay as written.
func SplitArrayLine(line string) []string {
	var tokens []string
	var cur strings.Builder
	inSingle, inDouble := false, false
	for _, ch := range line {
		switch {
		case ch == '\'' && !inDouble:
			inSingle = !inSingle
		case ch == '"' && !inSingle:
			inDouble = !inDouble
		case (ch == ' ' || ch == '\t') && !inSingle && !inDouble:
			if cur.Len() > 0 {
				tokens = append(tokens, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteRune(ch)
		}
	}
	if cur.Len() > 0 {
		tokens = append(tokens, cur.String())
	}
	return tokens
}

// arraySplit is the shell form of SplitArrayLine. It reads ARRAY_ARGS into _ARRAY_ARGV.
const arraySplit = `_ARRAY_ARGV=() _w= _q=
for ((_i = 0; _i < ${#ARRAY_ARGS}; _i++)); do
  _c=${ARRAY_ARGS:_i:1}
  if [[ $_c == [\"\'] && ( -z $_q || $_q == "$_c" ) ]]; then
    if [[ -z $_q ]]; then _q=$_c; else _q=; fi
  elif [[ $_c == [$' \t'] && -z $_q ]]; then
    if [[ -n $_w ]]; then _ARRAY_ARGV+=("$_w"); _w=; fi
  else
    _w+=$_c
  fi
done
if [[ -n $_w ]]; then _ARRAY_ARGV+=("$_w"); fi
`

// parseMemoryMB reads a memory a scheduler wrote, such as "8G", "1024M" or "512K", in MB.
//   - A bare number is MB, as in a scheduler's own directives and output. What a person types is read by units.ParseSizeInput.
//   - An error wraps ErrInvalidMemoryFormat.
func parseMemoryMB(memStr string) (int64, error) {
	mb, err := units.ParseMemoryMBWithDefault(memStr, "MB")
	if err != nil {
		return 0, fmt.Errorf("%w: %s", ErrInvalidMemoryFormat, memStr)
	}
	return mb, nil
}

// stripInlineComment removes an inline comment: everything from the first '#' outside quotes and not escaped.
// Returns the trimmed string without the comment.
func stripInlineComment(s string) string {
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

// directivePath writes a path for a directive line, in double quotes when the line would otherwise split or cut it.
//   - A path with no space, quote, backslash or '#' is written as it is.
func directivePath(path string) string {
	if !strings.ContainsAny(path, " \"'\\#") {
		return path
	}
	return `"` + directiveEscape.Replace(path) + `"`
}

// directiveEscape writes text for between double quotes on a directive line.
var directiveEscape = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

// unquotePath reads a path from a directive line: quotes group, and a backslash keeps the character after it.
func unquotePath(value string) string {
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
