package notation

import (
	"errors"
	"fmt"

	"github.com/condatainer/condatainer/internal/utils"
)

// CheckVariable checks a header line that sets an environment variable. lines holds the line of each name read so far, and gets this one.
//   - The name is a variable name, and a name set twice is refused, naming both lines.
//   - PATH is refused, since it is built when the container starts and a recorded value would be ignored.
//   - A value is required.
func CheckVariable(key string, line int, name, value string, lines map[string]int) error {
	var err error
	switch first, dup := lines[name]; {
	case !utils.IsVariableName(name):
		err = utils.Accepting(fmt.Errorf("%q is not a variable name", name), ": letters, digits and underscores, not starting with a digit")
	case name == "PATH":
		err = errors.New("PATH cannot be set, since CondaTainer builds it")
	case value == "":
		err = errors.New("value= is required")
	case dup:
		err = fmt.Errorf("%s is set on line %d too", name, first)
	default:
		lines[name] = line
		return nil
	}
	return ErrorAt(key, line, "%w", err)
}
