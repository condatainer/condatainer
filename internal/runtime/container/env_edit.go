package container

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/utils"
)

// ErrEnvChanged is the kind of error for a .env that changed after its text was read for an edit.
var ErrEnvChanged = errors.New("the file changed after it was opened")

// ReplaceEnvFile makes text the whole .env of a writable overlay. The overlay need not exist.
//   - was is the text the edit began with. When the file holds another, it is an ErrEnvChanged and nothing is written.
//   - A line that cannot be read, or one that sets PATH, is an ErrEnvLine that names each line, and nothing is written.
//   - Line ends become \n, and the last line gets one.
func ReplaceEnvFile(imgPath, was, text string) error {
	path := imgPath + ".env"
	text, _, err := checkEnvText(path, text)
	if err != nil {
		return err
	}
	return utils.UpdateFile(path, utils.PermFile, func(old []byte) ([]byte, error) {
		if unixLines(string(old)) != unixLines(was) {
			return nil, fmt.Errorf("%s: %w", path, ErrEnvChanged)
		}
		return []byte(text), nil
	})
}

// PlanEnvFile checks text as ReplaceEnvFile does and writes nothing.
//   - sidecar is what text says, and sets are its variables that was does not set so.
//   - add are those of helperVars that UnsetEnvVars returns once text is the .env.
func PlanEnvFile(imgPath, was, text string, helperVars []meta.EnvVar) (sidecar EnvSidecar, sets, add []meta.EnvVar, err error) {
	_, sidecar, err = checkEnvText(imgPath+".env", text)
	if err != nil {
		return sidecar, nil, nil, err
	}
	before, _, err := parseEnvSidecar([]byte(was))
	if err != nil {
		return sidecar, nil, nil, err
	}
	for _, v := range sidecar.Vars {
		if !slices.Contains(before.Vars, v) {
			sets = append(sets, v)
		}
	}
	add, err = undecidedVars(imgPath, sidecar, helperVars)
	return sidecar, sets, add, err
}

// checkEnvText returns text as the file at path would hold it, and what it says. A text that the file must not hold is an ErrEnvLine.
func checkEnvText(path, text string) (string, EnvSidecar, error) {
	text = unixLines(text)
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	sidecar, problems, err := parseEnvSidecar([]byte(text))
	if err != nil {
		return "", sidecar, err
	}
	if slices.ContainsFunc(sidecar.Vars, func(v meta.EnvVar) bool { return v.Key == "PATH" }) {
		for i, line := range strings.Split(text, "\n") {
			if name, _, ok := strings.Cut(line, "="); ok && strings.TrimSpace(name) == "PATH" {
				problems = append(problems, &notation.Error{Line: i + 1, Err: errors.New("PATH cannot be set here. Put programs in /cnt_env/bin")})
			}
		}
	}
	if len(problems) > 0 {
		bad := notation.InFile(path, problems...).(*notation.FileError)
		bad.Kind = ErrEnvLine
		return "", sidecar, bad
	}
	return text, sidecar, nil
}

// unixLines is text with every \r\n as \n, the form a browser's text box gives back.
func unixLines(text string) string { return strings.ReplaceAll(text, "\r\n", "\n") }
