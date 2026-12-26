package tool

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
)

// Error is a filesystem tool (mke2fs, debugfs, unsquashfs and others) that could not do its work on an image.
type Error struct {
	Op      string // what was being done, as a verb that takes the image: "resize", "read"
	Tool    string // the tool that failed
	Path    string // the image
	Output  string // what the tool printed
	BaseErr error  // why it failed
}

// Error is "cannot resize env.img: resize2fs failed: exit status 1", then the tool's own output, indented.
//   - A tool that never ran says only why.
func (e *Error) Error() string {
	var msg strings.Builder
	fmt.Fprintf(&msg, "cannot %s %s: ", e.Op, filepath.Base(e.Path))
	output := e.Output
	if exited := new(exec.ExitError); errors.As(e.BaseErr, &exited) {
		fmt.Fprintf(&msg, "%s failed: ", e.Tool)
		if output == "" {
			output = string(exited.Stderr)
		}
	}
	fmt.Fprint(&msg, e.BaseErr)
	for line := range strings.Lines(output) {
		if line = strings.TrimSpace(line); line != "" {
			fmt.Fprintf(&msg, "\n  %s", line)
		}
	}
	return msg.String()
}

// Unwrap allows errors.Is and errors.As to see BaseErr.
func (e *Error) Unwrap() error { return e.BaseErr }
