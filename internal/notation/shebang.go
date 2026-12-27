package notation

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"

	"github.com/condatainer/condatainer/internal/utils"
)

// ErrShebang reports a script whose first line is not an allowed interpreter line.
var ErrShebang = errors.New("first line must be #!/bin/bash or #!/usr/bin/env <interpreter>")

// errShebangWords reports a first line that names an allowed interpreter and gives it more than one word, which it cannot run with.
var errShebangWords = errors.New("the first line has too many words")

// ShebangCommand returns the interpreter and the argument a script's first line names, as the kernel reads it.
//   - The argument is the rest of the line as one string, and "" when there is none.
//   - A script whose first line CheckShebang refuses is an error.
func ShebangCommand(script []byte) (interpreter, argument string, err error) {
	if err := CheckShebang(script); err != nil {
		return "", "", err
	}
	first, _, _ := bytes.Cut(script, []byte("\n"))
	rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(first)), "#!"))
	if i := strings.IndexAny(rest, " \t"); i >= 0 {
		return rest[:i], strings.TrimSpace(rest[i:]), nil
	}
	return rest, "", nil
}

// CheckShebang reports whether a script's first line names an interpreter that every container has.
//   - Allowed: #!/bin/bash and #!/usr/bin/bash, and #!/usr/bin/env or #!/bin/env followed by an interpreter.
//   - The kernel passes the rest of the line as a single argument, so bash takes one option and env takes the interpreter alone.
//   - `env -S` splits that argument itself, so the interpreter after it takes options. env takes no other flag.
func CheckShebang(script []byte) error {
	first, _, _ := bytes.Cut(script, []byte("\n"))
	line := strings.TrimSpace(string(first))
	fields := strings.Fields(strings.TrimPrefix(line, "#!"))
	if !strings.HasPrefix(line, "#!") || len(fields) == 0 {
		return ErrShebang
	}
	program, rest := fields[0], fields[1:]
	switch program {
	case "/bin/bash", "/usr/bin/bash":
		if len(rest) > 1 {
			return utils.Refuse(errShebangWords, "first line can have only one option after %s, not %q", program, strings.Join(rest, " "))
		}
		return nil
	case "/usr/bin/env", "/bin/env":
		split := len(rest) > 0 && rest[0] == "-S"
		if split {
			rest = rest[1:]
		}
		if len(rest) == 0 || strings.HasPrefix(rest[0], "-") {
			return ErrShebang
		}
		if len(rest) > 1 && !split {
			return utils.Refuse(errShebangWords, "first line can have only the program name after %s; write \"%s -S %s\"", program, program, strings.Join(rest, " "))
		}
		return nil
	}
	return ErrShebang
}

// IsScriptFile reports whether a file's first line names an allowed interpreter, even with words it cannot run with. The error is of a file that cannot be read.
func IsScriptFile(file string) (bool, error) {
	err := CheckShebangFile(file)
	if errors.Is(err, ErrShebang) {
		return false, nil
	}
	if err != nil && !errors.Is(err, errShebangWords) {
		return false, err
	}
	return true, nil
}

// CheckShebangFile applies CheckShebang to the head of a file. A file that cannot be read gives that error.
func CheckShebangFile(file string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	head := make([]byte, 512)
	n, err := f.Read(head)
	if err != nil && err != io.EOF {
		return err
	}
	return CheckShebang(head[:n])
}
