package cmd

import (
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/utils/choice"
	"github.com/spf13/cobra"
)

// choiceValue is a flag value that takes one of a fixed set, and stores its full name.
type choiceValue struct {
	cmd     *cobra.Command
	value   *string
	choices choice.Set
}

func (c choiceValue) String() string {
	if c.value == nil {
		return ""
	}
	return *c.value
}

// Type is "string", so GetString reads the flag.
func (c choiceValue) Type() string { return "string" }

// Set refuses a value outside the set. The error lists the choices, so the usage is not printed after it. An empty value leaves an optional flag unset.
func (c choiceValue) Set(text string) error {
	if text == "" && *c.value == "" {
		return nil
	}
	name, err := c.choices.Parse(text)
	if err != nil {
		c.cmd.SilenceUsage = true
		return err
	}
	*c.value = name
	return nil
}

// choiceFlag declares a flag that takes one of choices, which it checks, completes and lists after help.
//   - *value is the default when the flag is declared. note ends the help, and may be empty.
func choiceFlag(cmd *cobra.Command, value *string, name, short string, choices choice.Set, help, note string) {
	cmd.Flags().VarP(choiceValue{cmd, value, choices}, name, short, help+": "+choices.String()+note)
	cmd.RegisterFlagCompletionFunc(name, cobra.FixedCompletions(choices.Names(), cobra.ShellCompDirectiveNoFileComp)) //nolint:errcheck
}

// firstArgCompletion completes the first argument with names, and offers nothing after it.
func firstArgCompletion(names []string) cobra.CompletionFunc {
	return func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
		if len(args) > 0 {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		return names, cobra.ShellCompDirectiveNoFileComp
	}
}

// layerFlag declares --layer. help starts its description, before the layers, and note ends it.
func layerFlag(cmd *cobra.Command, value *string, help, note string) {
	choiceFlag(cmd, value, "layer", "l", config.LayerChoices, help, note)
}
