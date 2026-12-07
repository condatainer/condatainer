package utils

import (
	"os"
)

// executable locates the running binary. Tests replace it.
var executable = os.Executable

// SelfPath is the path of the running condatainer, or the bare name when it
// cannot be read.
func SelfPath() string {
	exe, err := executable()
	if err != nil || exe == "" {
		return "condatainer"
	}
	return exe
}

// SelfCommand is SelfPath quoted for a shell: the word a job script or a
// remote command starts with, so it runs the binary that wrote it.
func SelfCommand() string {
	return ShellWord(SelfPath())
}
