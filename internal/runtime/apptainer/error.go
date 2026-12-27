package apptainer

import (
	"fmt"
	"os/exec"
	"strings"
	"syscall"
)

// ApptainerNotFoundError is returned when the apptainer binary cannot be found
type ApptainerNotFoundError struct {
	Path string // The configured path or command name; empty when none is configured
}

func (e *ApptainerNotFoundError) Error() string {
	if e.Path == "" {
		return "host_apptainer is not set"
	}
	return fmt.Sprintf("apptainer not found: %s", e.Path)
}

// ApptainerError represents errors from apptainer command execution
type ApptainerError struct {
	Op         string // Operation being performed (e.g., "build", "exec", "pull")
	Cmd        string // Full command that was executed
	Path       string // Container/image path (optional)
	Output     string // Command output (stdout/stderr)
	BaseErr    error  // Underlying error
	HideOutput bool   // Suppress output in the formatted error
}

// Unwrap allows errors.Is/As to see the underlying BaseErr
func (e *ApptainerError) Unwrap() error {
	return e.BaseErr
}

// ExitCode returns the exit code of the underlying command, or -1 when it did not run.
//   - A command ended by a signal has 128 plus the signal, as in a shell.
func (e *ApptainerError) ExitCode() int {
	exitErr, ok := e.BaseErr.(*exec.ExitError)
	if !ok {
		return -1
	}
	if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return exitErr.ExitCode()
}

func (e *ApptainerError) Error() string {
	hint := e.analyzeError()

	var msg strings.Builder
	if e.Path != "" {
		fmt.Fprintf(&msg, "Apptainer failed to %s %s.\n",
			e.Op, e.Path)
	} else {
		fmt.Fprintf(&msg, "Apptainer %s failed.\n", e.Op)
	}

	if e.Output != "" && !e.HideOutput {
		cleanOut := strings.TrimSpace(e.Output)
		if cleanOut != "" {
			fmt.Fprintf(&msg, "\t%s: %s\n",
				"Output",
				cleanOut)
		}
	}

	if hint != "" {
		fmt.Fprintf(&msg, "\t%s %s\n",
			"Hint:", hint)
	}

	fmt.Fprintf(&msg, "\t%s: %v",
		"Error", e.BaseErr)
	return msg.String()
}

func (e *ApptainerError) analyzeError() string {
	out := e.Output
	if strings.Contains(out, "FATAL:") && strings.Contains(out, "container creation failed") {
		return "Container creation failed. Check if the base image path is correct."
	}
	if strings.Contains(out, "not a squashfs image") {
		return "The SIF image appears corrupted or invalid."
	}
	if strings.Contains(out, "No space left on device") {
		return "Host storage is full."
	}
	if strings.Contains(out, "Permission denied") {
		return "You do not have permission to access the container image or bind path."
	}
	if strings.Contains(out, "not found") && strings.Contains(out, "command") {
		return "The command was not found inside the container."
	}
	return ""
}
