package cmd

import (
	"fmt"

	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/runtime/container"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var helperEnvAddCmd = &cobra.Command{
	Use:   "env-add [flags] <env.img> <NAME=value>...",
	Short: "Add variables to an environment overlay",
	Long: `Add variables to an environment overlay.

- Each is a line of env.img.env, with an optional ## note.
- A variable that is set or unset there, or in env.sqf, stays as it is.`,
	Example: `  condatainer _helper env-add env.img 'R_LIBS_USER=/cnt_pkg/R/%v  ## R packages'`,
	Args:    cobra.MinimumNArgs(2),
	RunE:    runHelperEnvAdd,
}

func runHelperEnvAdd(cmd *cobra.Command, args []string) error {
	cmd.SilenceUsage = true
	img := args[0]
	if err := requireWritableOverlay(img); err != nil {
		return err
	}
	var vars []meta.EnvVar
	for _, line := range args[1:] {
		name, value, note, ok, err := notation.Assignment(line)
		if err == nil && (!ok || !utils.IsVariableName(name)) {
			err = errNotEnvSetting
		}
		if err != nil {
			return fmt.Errorf("%q: %w", line, err)
		}
		vars = append(vars, meta.EnvVar{Key: name, Value: value, Note: note})
	}
	added, err := container.AddEnvVars(img, vars)
	if err != nil {
		return err
	}
	for _, v := range added {
		utils.PrintMessage("Set %s in %s", notation.FormatAssignment(v.Key, v.Value, ""), displayPath(img+".env"))
	}
	return nil
}
