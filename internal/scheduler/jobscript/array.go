package jobscript

import (
	"fmt"
	"io"
	"strings"

	"github.com/condatainer/condatainer/internal/utils"
)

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
		fmt.Fprintf(w, "exec >> %s.out 2>> %s.err\n", logBase, logBase)
	} else {
		fmt.Fprintf(w, "exec &>> %s.log\n", logBase)
	}
	fmt.Fprintln(w)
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
