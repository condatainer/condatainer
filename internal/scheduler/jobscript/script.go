// Package jobscript writes the script of a job, the same for every scheduler but for the parts its Kind gives.
package jobscript

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/units"
)

// JobHome, when non-empty, is the HOME every generated job script sets for itself.
// It is set once the config is loaded.
var JobHome string

// Write writes the script of a job for the scheduler k, and returns the path to submit. h is this machine as k sees it.
//   - It sets the job's Stdout and Stderr to the paths the job logs to, /dev/null for an array.
//   - Nothing is written when the job is refused.
func Write(k *model.Kind, h model.Host, job *model.JobSpec, dir string) (string, error) {
	if err := checkJobLines(job, dir); err != nil {
		return "", err
	}
	WarnIgnored(k, job.Specs)
	name := "job"
	if job.Name != "" {
		name = safeJobName(job.Name)
	}
	separateLogs := setLogPaths(job, filepath.Join(dir, name+".log"))

	path := filepath.Join(dir, name+k.Script.Ext)
	files := []string{path}
	if k.Script.SubmitFile != nil {
		files = append(files, filepath.Join(dir, name+".sub"))
	}
	text, err := jobScriptText(k, h, job, dir, name, separateLogs, files)
	if err != nil {
		return "", err
	}

	if dir != "" {
		if err := utils.MkdirAllShared(dir); err != nil {
			return "", model.NewScriptCreationError(job.Name, dir, err)
		}
	}
	if err := writeScriptFile(path, text, job.UniqueName); err != nil {
		return "", model.NewScriptCreationError(job.Name, path, err)
	}
	if k.Script.SubmitFile == nil {
		return path, nil
	}
	submit := files[1]
	if err := writeJobFile(submit, k.Script.SubmitFile(job, path), job.UniqueName); err != nil {
		os.Remove(path) //nolint:errcheck // the name is not this job's: the next one takes it whole
		return "", model.NewScriptCreationError(job.Name, submit, err)
	}
	return submit, nil
}

var warnedIgnored sync.Map

// WarnIgnored warns about each request of specs that has no effect on a job of k. One text is shown once, since a command can submit many jobs.
func WarnIgnored(k *model.Kind, specs *model.ScriptSpecs) {
	if k.Ignored == nil || specs == nil {
		return
	}
	for _, text := range k.Ignored(specs) {
		if _, seen := warnedIgnored.LoadOrStore(text, true); !seen {
			utils.PrintWarning("%s", text)
		}
	}
}

// maxNameSuffix is the last -N a job's file name takes before WriteNew fails.
const maxNameSuffix = 99

// WriteNew is Write under a name of the job's own: job.Name and the time, else that with -2, -3, ..., whichever is free first. job.Name becomes that name.
//   - A name is taken by creating its script, so two jobs of one name in the same second never share one.
func WriteNew(k *model.Kind, h model.Host, job *model.JobSpec, dir string, now time.Time) (path string, err error) {
	base, control := job.Name+now.Format("_20060102_150405"), job.Specs.Control
	job.Name, job.UniqueName = base, true
	for i := 2; ; i++ {
		// Writing a script sets the log paths from the name.
		job.Specs.Control = control
		path, err = Write(k, h, job, dir)
		if !errors.Is(err, os.ErrExist) || i > maxNameSuffix {
			return path, err
		}
		job.Name = fmt.Sprintf("%s-%d", base, i)
	}
}

// setLogPaths decides where a job logs, and reports whether an array's tasks log errors to a file of their own.
//   - An array logs to /dev/null, since each task opens its own log.
//   - Another job logs to log when the script names no output or the caller overrides it.
func setLogPaths(job *model.JobSpec, log string) (separate bool) {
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
func jobScriptText(k *model.Kind, h model.Host, job *model.JobSpec, dir, name string, separateLogs bool, files []string) ([]byte, error) {
	w := &bytes.Buffer{}
	specs, parts := job.Specs, k.Script

	fmt.Fprintln(w, "#!/bin/bash")
	if parts.Directives != nil {
		lines, err := parts.Directives(job, h)
		if err != nil {
			return nil, err
		}
		for _, line := range lines {
			fmt.Fprintf(w, "%s %s\n", k.Prefix, line)
		}
	}
	fmt.Fprintln(w)
	if parts.Begin != nil {
		io.WriteString(w, parts.Begin(job)) //nolint:errcheck
	}

	if parts.SetWorkDir && specs.Control.WorkDir != "" {
		fmt.Fprintf(w, "cd %s || exit 1\n\n", utils.ShellQuote(specs.Control.WorkDir))
	}
	rs := specs.Spec
	if parts.Exports != nil {
		rs = parts.Exports(rs)
	}
	if rs != nil {
		writeResourceExports(w, rs, k.Env.Job)
		var memVar, nodeRanks string
		if parts.MemVar != nil {
			memVar = parts.MemVar(rs)
		}
		if parts.NodeRanks != nil {
			nodeRanks = parts.NodeRanks(rs, h)
		}
		writeGivenMem(w, rs, memVar, nodeRanks)
	}
	writeLoginNodeExport(w)

	jobID := parts.JobID
	var arrayRows []model.HeaderRow
	if job.Array != nil {
		line := parts.ArrayLine
		if line == "" {
			line = parts.ArrayIndex
		}
		writeArrayBlock(w, line, job.Array.InputFile, dir, name, job.Array.Count, separateLogs)
		if parts.ArrayJobID != "" {
			jobID = parts.ArrayJobID
			arrayRows = append(arrayRows, model.HeaderRow{Name: "Array Job ID", Value: jobID})
		}
		arrayRows = append(arrayRows, model.HeaderRow{Name: "Array Index", Value: parts.ArrayIndex},
			model.HeaderRow{Name: "Array File", Value: arrayFileRef}, model.HeaderRow{Name: "Array Args", Value: "$ARRAY_ARGS"})
	}
	writeJobHeader(w, jobID, specs, units.FormatTimeDetail, job.Metadata, arrayRows)

	if job.HandlesStop {
		fmt.Fprintf(w, "\n%s\n_EXIT_CODE=$?\n\n", job.Command)
	} else {
		fmt.Fprintf(w, "\n%s\n", stoppable(job.Command, k.StopSignals))
	}
	writeJobFooter(w, jobID)

	// Where each run reads the script, no task of an array may remove it, nor a run that was stopped and may run again.
	if !utils.DebugMode && !job.KeepScript && !(k.ReadScriptAtStart && job.Array != nil) {
		unless := ""
		if k.ReadScriptAtStart {
			fmt.Fprint(w, "\n# Self-dispose\n")
			if !job.HandlesStop {
				unless = "[ $_STOPPED = 1 ] || "
			}
		}
		fmt.Fprintf(w, "%srm -f %s\n", unless, utils.ShellWords(files))
	}
	fmt.Fprintln(w, "exit $_EXIT_CODE")
	return w.Bytes(), nil
}

// stoppable is the script lines that run a simple command, pass a stop on to it and set _EXIT_CODE once it has ended.
//   - Any of signals is a stop. The command gets TERM for each, and _STOPPED is then 1.
//   - A shell runs a trap only between commands, so the command runs in the background and the shell waits.
//   - The subshell becomes the command, so _CHILD is the command itself. Its lines also hold a here-document.
//   - A stop that lands before _CHILD is set is passed on right after.
//   - wait returns early for a signal, so it is repeated until the command is gone.
func stoppable(command string, signals []string) string {
	names := strings.Join(signals, " ")
	return `_CHILD= _STOPPED=0
trap '_STOPPED=1; [ -n "$_CHILD" ] && kill -TERM "$_CHILD" 2>/dev/null' ` + names + `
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
trap - ` + names + `
`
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
//   - A job with one rank prints its node name. An MPI job does not, since the script runs on one of its nodes only. It prints the number of nodes when specs has one.
//   - formatTime renders rs.Time for a person to read, as the footer does. nil skips that line.
//   - Names, paths and metadata values print as written. The job's shell reads jobIDVar and the values of expanded.
func writeJobHeader(w io.Writer, jobIDVar string, specs *model.ScriptSpecs, formatTime func(time.Duration) string, metadata, expanded []model.HeaderRow) {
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
	rs := (*model.ResourceSpec)(nil)
	if specs != nil {
		rs = specs.Spec
	}
	isMPI := rs != nil && rs.GetRanks() > 1
	if !isMPI {
		fmt.Fprintln(w, "echo \"Node:       ${HOSTNAME:-$(hostname)}\"")
	}
	if rs != nil {
		cpuLabel, memLabel := "CPUs:      ", "Mem:       "
		if isMPI {
			if rs.Nodes > 0 {
				fmt.Fprintf(w, "echo \"Nodes:      %d\"\n", rs.Nodes)
			}
			fmt.Fprintf(w, "echo \"Ranks:      %d\"\n", rs.GetRanks())
			cpuLabel, memLabel = "CPUs/Rank: ", "Mem/Rank:  "
		}
		if rs.CpusPerRank > 0 {
			fmt.Fprintf(w, "echo \"%s %d\"\n", cpuLabel, rs.CpusPerRank)
		}
		if rs.SharesNodeMem() {
			fmt.Fprintf(w, "echo \"%s ${MEM}M\"\n", memLabel)
		} else if memPerRankMB := rs.GetMemPerRankMB(); memPerRankMB > 0 {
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
	line := func(row model.HeaderRow) string {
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

// checkJobLines refuses a job whose name, paths or accounting values hold a control character: a newline would end the line they are written in.
func checkJobLines(jobSpec *model.JobSpec, outputDir string) error {
	c := jobSpec.Specs.Control
	for _, value := range []string{jobSpec.Name, outputDir, c.JobName, c.WorkDir, c.AbsStdout(), c.AbsStderr(), c.Partition, c.Account, c.MailUser} {
		if strings.ContainsFunc(value, unicode.IsControl) {
			return fmt.Errorf("%w: %q", model.ErrControlChar, value)
		}
	}
	return nil
}

// safeJobName converts a job name to a filesystem-safe string by replacing "/" with "--".
func safeJobName(name string) string {
	return strings.ReplaceAll(name, "/", "--")
}
