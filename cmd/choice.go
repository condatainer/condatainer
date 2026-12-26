package cmd

import (
	"slices"
	"strings"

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

// choiceListValue is a flag value that takes several of a fixed set, comma separated or repeated, and stores each full name once.
type choiceListValue[T ~string] struct {
	cmd     *cobra.Command
	values  *[]T
	choices choice.Set
}

func (c choiceListValue[T]) String() string {
	if c.values == nil {
		return ""
	}
	names := make([]string, len(*c.values))
	for i, value := range *c.values {
		names[i] = string(value)
	}
	return strings.Join(names, ",")
}

func (c choiceListValue[T]) Type() string { return "string" }

// Set adds the values in text. One outside the set is refused, and the usage is not printed after it.
func (c choiceListValue[T]) Set(text string) error {
	for _, part := range strings.Split(text, ",") {
		name, err := c.choices.Parse(part)
		if err != nil {
			c.cmd.SilenceUsage = true
			return err
		}
		if value := T(name); !slices.Contains(*c.values, value) {
			*c.values = append(*c.values, value)
		}
	}
	return nil
}

// choiceListFlag declares a flag that takes any of choices, which it checks, completes and lists after help. Completion offers what the list does not hold yet.
func choiceListFlag[T ~string](cmd *cobra.Command, values *[]T, name, short string, choices choice.Set, help string) {
	cmd.Flags().VarP(choiceListValue[T]{cmd, values, choices}, name, short, help+": "+choices.String())
	cmd.RegisterFlagCompletionFunc(name, func(_ *cobra.Command, _ []string, typed string) ([]string, cobra.ShellCompDirective) { //nolint:errcheck
		before := typed[:strings.LastIndex(typed, ",")+1]
		var out []string
		for _, option := range choices.Names() {
			if !slices.Contains(strings.Split(before, ","), option) {
				out = append(out, before+option)
			}
		}
		return out, cobra.ShellCompDirectiveNoFileComp
	})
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
