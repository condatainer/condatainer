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
	"time"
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
// Shared helper used by all scheduler ReadScriptSpecs implementations.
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

// parseScript is the two-stage pipeline behind each scheduler's ReadScriptSpecs.
//   - Stage 1, ParseRuntimeConfig (job control), is critical. An error stops it, and its fields never reach RemainingFlags.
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

// writeScriptFile writes a job script, which is executable.
//   - With unique it fails with os.ErrExist when the path is taken, and never overwrites it.
//   - A file that could not be written whole is removed.
func writeScriptFile(path string, data []byte, unique bool) error {
	if err := writeJobFile(path, data, unique); err != nil {
		return err
	}
	if err := utils.MakeExecutable(path); err != nil {
		os.Remove(path) //nolint:errcheck
		return err
	}
	return nil
}

// writeJobFile is writeScriptFile for a file that is not run.
func writeJobFile(path string, data []byte, unique bool) error {
	create := utils.CreateFileWritable
	if unique {
		create = utils.CreateFileNew
	}
	file, err := create(path)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if err = errors.Join(err, file.Close()); err != nil {
		os.Remove(path) //nolint:errcheck
	}
	return err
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

// writeJobHeader writes the job info echo block.
//   - With JobHome set it first replaces HOME, saving the current one in CNT_REAL_HOME.
//   - jobIDVar is the shell expression for the job ID.
//   - Resource lines print only when specs.Spec is set, and specs.ScriptPath when present.
//   - A job with one rank prints its node name. An MPI job does not, since the script runs on one of its nodes only.
//   - formatTime renders rs.Time for a person to read, as the footer does. nil skips that line.
//   - Names, paths and metadata values print as written. The job's shell reads jobIDVar and the values of expanded.
func writeJobHeader(w io.Writer, jobIDVar string, specs *ScriptSpecs, formatTime func(time.Duration) string, metadata, expanded []HeaderRow) {
	if JobHome != "" {
		fmt.Fprintln(w, "# Replace HOME (home_override)")
		fmt.Fprintf(w, "export %s=\"${%s:-${HOME:-}}\"\n", utils.EnvRealHome, utils.EnvRealHome)
		fmt.Fprintf(w, "export HOME=%s\n", utils.ShellQuote(JobHome))
		fmt.Fprintln(w, "mkdir -p \"$HOME\"")
	}
	fmt.Fprintln(w, "# Print job information")
	fmt.Fprintln(w, "_START_TIME=$SECONDS")
	// io.WriteString, not Fprintln: the line holds printf directives for the shell.
	io.WriteString(w, "_format_time() { local s=$1 d=$(($1/86400)); if [ $d -gt 0 ]; then printf '%d-' $d; s=$((s%86400)); fi; printf '%02d:%02d:%02d' $((s/3600)) $((s%3600/60)) $((s%60)); }\n") //nolint:errcheck
	fmt.Fprintln(w, "echo \"========================================\"")
	fmt.Fprintf(w, "echo \"Job ID:     %s\"\n", jobIDVar)
	jobName := ""
	if specs != nil {
		jobName = specs.Control.JobName
	}
	writeEcho(w, "Job Name:   "+jobName)
	if specs != nil && specs.ScriptPath != "" {
		writeEcho(w, "Script:     "+specs.ScriptPath)
	}

	// Extract ResourceSpec (may be nil when the resources did not parse)
	rs := (*ResourceSpec)(nil)
	if specs != nil {
		rs = specs.Spec
	}
	isMPI := rs != nil && rs.GetNtasks() > 1
	if !isMPI {
		fmt.Fprintln(w, "echo \"Node:       ${HOSTNAME:-$(hostname)}\"")
	}
	if rs != nil {
		nodes := rs.Nodes
		if nodes <= 0 {
			nodes = 1
		}
		cpuLabel, memLabel := "CPUs:      ", "Mem:       "
		if isMPI {
			fmt.Fprintf(w, "echo \"Nodes:      %d\"\n", nodes)
			fmt.Fprintf(w, "echo \"Ranks:      %d\"\n", rs.GetNtasks())
			if rs.TasksPerNode > 0 {
				fmt.Fprintf(w, "echo \"Ranks/Node: %d\"\n", rs.TasksPerNode)
			}
			cpuLabel, memLabel = "CPUs/Rank: ", "Mem/Rank:  "
		}
		if rs.CpusPerTask > 0 {
			fmt.Fprintf(w, "echo \"%s %d\"\n", cpuLabel, rs.CpusPerTask)
		}
		if memPerTaskMB := rs.GetMemPerTaskMB(); memPerTaskMB > 0 {
			fmt.Fprintf(w, "echo \"%s %s\"\n", memLabel, units.FormatSizeInput(memPerTaskMB))
		}
		if rs.Time > 0 && formatTime != nil {
			fmt.Fprintf(w, "echo \"Time:       %s\"\n", formatTime(rs.Time))
		}
	}
	fmt.Fprintln(w, "echo \"PWD:        $(pwd)\"")
	width := 0
	for _, row := range slices.Concat(metadata, expanded) {
		width = max(width, len(row.Name))
	}
	line := func(row HeaderRow) string {
		return fmt.Sprintf("%s:%s %s", row.Name, strings.Repeat(" ", width-len(row.Name)+4), row.Value)
	}
	for _, row := range metadata {
		if row.Value != "" {
			writeEcho(w, line(row))
		}
	}
	for _, row := range expanded {
		fmt.Fprintf(w, "echo \"%s\"\n", line(row))
	}
	fmt.Fprintf(w, "%s\n", "echo \"Started:    $(date '+%Y-%m-%d %T')\"")
	fmt.Fprintln(w, "echo \"========================================\"")
	// Per-job proxy: start tunnel back to the submitting login node.
	// A failed start prints its reason to the job log and does not fail the job.
	if specs != nil && specs.ProxyVia != "" {
		fmt.Fprintf(w, "%s proxy start --via %s || true\n", utils.SelfCommand(), specs.ProxyVia)
	}
}

// writeEcho writes a command that prints line as written.
func writeEcho(w io.Writer, line string) {
	fmt.Fprintf(w, "echo %s\n", utils.ShellQuote(line))
}

// writeJobFooter writes the job completion footer echo block to w.
// jobIDVar is the shell expression for the job ID (e.g. "$SLURM_JOB_ID").
func writeJobFooter(w io.Writer, jobIDVar string) {
	fmt.Fprintln(w, "echo \"========================================\"")
	fmt.Fprintf(w, "echo \"Job ID:    %s\"\n", jobIDVar)
	fmt.Fprintln(w, "echo \"Elapsed:   $(_format_time $(($SECONDS - $_START_TIME)))\"")
	fmt.Fprintf(w, "%s\n", "echo \"Completed: $(date '+%Y-%m-%d %T')\"")
	fmt.Fprintln(w, "echo \"Exit Code: $_EXIT_CODE\"")
	fmt.Fprintln(w, "echo \"========================================\"")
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

// writeArrayBlock writes the block that extracts this task's line from inputFile into ARRAY_ARGS, splits it into _ARRAY_ARGV, and redirects output to logDir.
//   - inputFile, logDir and jobName are literal text.
//   - Call it after the scheduler directives and before writeJobHeader.
//   - taskIDVar is the 1-based task index expression, also the sed line number.
//   - Log names use jobName, the index padded to the width of count, and _ARRAY_TAG.
//   - _ARRAY_TAG is ARRAY_ARGS made filename-safe: non-alphanumerics become "_", runs squeeze, capped at 40 characters.
//   - Combined output goes to .log, or to .out and .err when separateOutput is set.
func writeArrayBlock(w io.Writer, taskIDVar, inputFile, logDir, jobName string,
	count int, separateOutput bool) {

	padWidth := len(fmt.Sprintf("%d", count))
	fmt.Fprintln(w, "# Array job: extract input and redirect output")
	fmt.Fprintf(w, "_ARRAY_IDX=%s\n", taskIDVar)
	fmt.Fprintf(w, "_ARRAY_FILE=%s\n", utils.ShellWord(inputFile))
	fmt.Fprintf(w, "ARRAY_ARGS=$(sed -n \"${_ARRAY_IDX}p\" %s)\n", utils.ShellWord(inputFile))
	fmt.Fprintln(w, `ARRAY_ARGS=${ARRAY_ARGS%$'\r'}`) // a Windows line ending
	fmt.Fprintln(w, "export ARRAY_ARGS")
	io.WriteString(w, arraySplit) //nolint:errcheck
	fmt.Fprintf(w, "_ARRAY_TAG=$(printf '%%s' \"$ARRAY_ARGS\" | tr -cs '[:alnum:]_-' '_' | cut -c1-40)\n")
	fmt.Fprintln(w, "_ARRAY_TAG=${_ARRAY_TAG%_}")
	fmt.Fprintf(w, "_PADDED_IDX=$(printf \"%%0%dd\" \"$_ARRAY_IDX\")\n", padWidth)

	logBase := utils.ShellWord(logDir+"/"+jobName) + "\"_${_PADDED_IDX}_${_ARRAY_TAG}\""
	if separateOutput {
		fmt.Fprintf(w, "exec > %s.out 2> %s.err\n", logBase, logBase)
	} else {
		fmt.Fprintf(w, "exec &> %s.log\n", logBase)
	}
	fmt.Fprintln(w)
}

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
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(path) + `"`
}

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

// checkJobLines refuses a job whose name, paths or accounting values hold a control character: a newline would end the line they are written in.
func checkJobLines(jobSpec *JobSpec, outputDir string) error {
	c := jobSpec.Specs.Control
	for _, value := range []string{jobSpec.Name, outputDir, c.JobName, c.WorkDir, c.AbsStdout(), c.AbsStderr(), c.Partition, c.Account, c.MailUser} {
		if strings.ContainsFunc(value, unicode.IsControl) {
			return fmt.Errorf("%w: %q", ErrControlChar, value)
		}
	}
	return nil
}
