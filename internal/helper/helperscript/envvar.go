package helperscript

import (
	"errors"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/notation"
)

// envVarLine is an #ENV_VAR: line: the variable, value= for what it is set to, and desc= for what it does.
type envVarLine struct {
	Name  string `part:",value" doc:"the variable name. 'PATH' cannot be set"`
	Value string `part:"value" doc:"Required. What the variable is set to. '{prefix}' is the Conda environment, '/cnt_env'."`
	Desc  string `part:"desc" doc:"What the variable does, such as 'R packages in their own folder'."`
	Line  int    `part:",line"`
}

// readEnvVars checks the #ENV_VAR: lines and returns them in the order written. What did check is returned with the error.
func readEnvVars(lines []envVarLine) ([]meta.EnvVar, error) {
	var out []meta.EnvVar
	var problems []error
	seen := map[string]int{}
	for _, l := range lines {
		if err := notation.CheckVariable("#ENV_VAR", l.Line, l.Name, l.Value, seen); err != nil {
			problems = append(problems, err)
			continue
		}
		out = append(out, meta.EnvVar{Key: l.Name, Value: l.Value, Note: l.Desc})
	}
	return out, errors.Join(problems...)
}
