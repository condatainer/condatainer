package scheduler

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
)

// scriptParts is what a scheduler adds to the job script that every scheduler shares.
//   - The IDs and the index are shell text that the job expands.
type scriptParts struct {
	ext        string                                   // the extension of the script
	directives func(*JobSpec, Host) ([]string, error)   // its directives without the prefix, nil when a script holds none
	submitFile func(job *JobSpec, script string) []byte // the .sub file that is submitted in place of the script, nil for none
	exports    func(*ResourceSpec) *ResourceSpec        // the resources the script exports, nil for the job's own
	setWorkDir bool                                     // the script changes into the working directory, since no directive does

	jobID      string // the ID a job's log shows
	arrayJobID string // the ID of a whole array, "" when jobID is not one
	arrayIndex string // the index of an array task
	arrayLine  string // the task's line in the --array file, counted from 1, "" when it is arrayIndex
}

// directiveLines collects the directives of a script.
type directiveLines []string

func (d *directiveLines) add(format string, args ...any) {
	*d = append(*d, fmt.Sprintf(format, args...))
}

// WriteJobScript writes the script of a job for the scheduler k, and returns the path to submit.
//   - It sets the job's Stdout and Stderr to the paths the job logs to, /dev/null for an array.
//   - Nothing is written when the job is refused.
func WriteJobScript(k *Kind, job *JobSpec, dir string) (string, error) {
	if err := checkJobLines(job, dir); err != nil {
		return "", err
	}
	name := "job"
	if job.Name != "" {
		name = safeJobName(job.Name)
	}
	separateLogs := setLogPaths(job, filepath.Join(dir, name+".log"))

	path := filepath.Join(dir, name+k.script.ext)
	files := []string{path}
	if k.script.submitFile != nil {
		files = append(files, filepath.Join(dir, name+".sub"))
	}
	text, err := jobScriptText(k, job, dir, name, separateLogs, files)
	if err != nil {
		return "", err
	}

	if dir != "" {
		if err := utils.MkdirAllShared(dir); err != nil {
			return "", NewScriptCreationError(job.Name, dir, err)
		}
	}
	if err := writeScriptFile(path, text, job.UniqueName); err != nil {
		return "", NewScriptCreationError(job.Name, path, err)
	}
	if k.script.submitFile == nil {
		return path, nil
	}
	submit := files[1]
	if err := writeJobFile(submit, k.script.submitFile(job, path), job.UniqueName); err != nil {
		os.Remove(path) //nolint:errcheck // the name is not this job's: the next one takes it whole
		return "", NewScriptCreationError(job.Name, submit, err)
	}
	return submit, nil
}

// setLogPaths decides where a job logs, and reports whether an array's tasks log errors to a file of their own.
//   - An array logs to /dev/null, since each task opens its own log.
//   - Another job logs to log when the script names no output or the caller overrides it.
func setLogPaths(job *JobSpec, log string) (separate bool) {
	c := &job.Specs.Control
	if job.Array != nil {
		separate = c.Stderr != "" && c.Stderr != c.Stdout
		c.Stdout, c.Stderr = os.DevNull, os.DevNull
		return separate
	}
	if job.Name != "" && (job.OverrideOutput || c.Stdout == "") {
		c.Stdout = log
	}
	if c.Stderr == "" {
		c.Stderr = c.Stdout
	}
	return false
}

// jobScriptText is the text of a job script. files are the job's own files, which it removes when it ends.
func jobScriptText(k *Kind, job *JobSpec, dir, name string, separateLogs bool, files []string) ([]byte, error) {
	w := &bytes.Buffer{}
	specs, parts := job.Specs, k.script

	fmt.Fprintln(w, "#!/bin/bash")
	if parts.directives != nil {
		lines, err := parts.directives(job, hostFor(k))
		if err != nil {
			return nil, err
		}
		for _, line := range lines {
			fmt.Fprintf(w, "%s %s\n", k.prefix, line)
		}
	}
	fmt.Fprintln(w)

	if parts.setWorkDir && specs.Control.WorkDir != "" {
		fmt.Fprintf(w, "cd %s || exit 1\n\n", utils.ShellQuote(specs.Control.WorkDir))
	}
	rs := specs.Spec
	if parts.exports != nil {
		rs = parts.exports(rs)
	}
	if rs != nil {
		writeResourceExports(w, rs, k.env.Job)
	}
	writeLoginNodeExport(w)

	jobID := parts.jobID
	var arrayRows []HeaderRow
	if job.Array != nil {
		line := parts.arrayLine
		if line == "" {
			line = parts.arrayIndex
		}
		writeArrayBlock(w, line, job.Array.InputFile, dir, name, job.Array.Count, separateLogs)
		if parts.arrayJobID != "" {
			jobID = parts.arrayJobID
			arrayRows = append(arrayRows, HeaderRow{"Array Job ID", jobID})
		}
		arrayRows = append(arrayRows, HeaderRow{"Array Index", parts.arrayIndex},
			HeaderRow{"Array File", arrayFileRef}, HeaderRow{"Array Args", "$ARRAY_ARGS"})
	}
	writeJobHeader(w, jobID, specs, units.FormatTimeDetail, job.Metadata, arrayRows)

	if job.HandlesStop {
		fmt.Fprintf(w, "\n%s\n_EXIT_CODE=$?\n\n", job.Command)
	} else {
		fmt.Fprintf(w, "\n%s\n", stoppable(job.Command))
	}
	writeJobFooter(w, jobID)

	// A scheduler that takes a submit file reads the script when each task starts, so no task of an array may remove it.
	readAtStart := parts.submitFile != nil
	if !utils.DebugMode && !job.KeepScript && !(readAtStart && job.Array != nil) {
		if readAtStart {
			fmt.Fprint(w, "\n# Self-dispose\n")
		}
		fmt.Fprintf(w, "rm -f %s\n", utils.ShellWords(files))
	}
	fmt.Fprintln(w, "exit $_EXIT_CODE")
	return w.Bytes(), nil
}

// stoppable is the script lines that run a simple command, pass a stop on to it and set _EXIT_CODE once it has ended.
//   - A shell runs a trap only between commands, so the command runs in the background and the shell waits.
//   - The subshell becomes the command, so _CHILD is the command itself. Its lines also hold a here-document.
//   - A stop that lands before _CHILD is set is passed on right after.
//   - wait returns early for a signal, so it is repeated until the command is gone.
func stoppable(command string) string {
	return `_CHILD= _STOPPED=0
trap '_STOPPED=1; [ -n "$_CHILD" ] && kill -TERM "$_CHILD" 2>/dev/null' TERM INT
(
exec ` + command + `
) <&0 &
_CHILD=$!
[ $_STOPPED = 1 ] && kill -TERM "$_CHILD" 2>/dev/null
while :; do
  wait "$_CHILD"
  _EXIT_CODE=$?
  kill -0 "$_CHILD" 2>/dev/null || break
done
trap - TERM INT
`
}

// arrayRange is the range of an array's tasks, such as "1-9", or "1-9%2" with at most 2 at once.
func arrayRange(a *ArraySpec) string {
	r := fmt.Sprintf("1-%d", a.Count)
	if a.Limit > 0 {
		r += fmt.Sprintf("%%%d", a.Limit)
	}
	return r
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
	isMPI := rs != nil && rs.GetRanks() > 1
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
			fmt.Fprintf(w, "echo \"Ranks:      %d\"\n", rs.GetRanks())
			if rs.RanksPerNode > 0 {
				fmt.Fprintf(w, "echo \"Ranks/Node: %d\"\n", rs.RanksPerNode)
			}
			cpuLabel, memLabel = "CPUs/Rank: ", "Mem/Rank:  "
		}
		if rs.CpusPerRank > 0 {
			fmt.Fprintf(w, "echo \"%s %d\"\n", cpuLabel, rs.CpusPerRank)
		}
		if memPerRankMB := rs.GetMemPerRankMB(); memPerRankMB > 0 {
			fmt.Fprintf(w, "echo \"%s %s\"\n", memLabel, units.FormatSizeInput(memPerRankMB))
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
