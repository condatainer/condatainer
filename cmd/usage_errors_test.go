package cmd

import (
	"errors"
	"testing"

	"github.com/spf13/cobra"
)

// Every way to type a command wrong is said in plain words. The messages of cobra are matched as text, so this fails when they change.
func TestUsageError(t *testing.T) {
	tree := func(args cobra.PositionalArgs) *cobra.Command {
		root := &cobra.Command{Use: "condatainer", SilenceErrors: true, SilenceUsage: true}
		group := &cobra.Command{Use: "group"}
		do := &cobra.Command{Use: "do [flags] <thing>", Args: args, ValidArgs: []string{"bash", "zsh"}, RunE: func(*cobra.Command, []string) error { return errors.New("its own error") }}
		do.Flags().BoolP("all", "a", false, "")
		do.Flags().Bool("one", false, "")
		do.Flags().IntP("num", "n", 0, "")
		do.MarkFlagsMutuallyExclusive("all", "one")
		group.AddCommand(do)
		root.AddCommand(group)
		return root
	}
	const usage = "\nUsage: condatainer group do [flags] <thing>"
	for _, tc := range []struct {
		args  cobra.PositionalArgs
		typed []string
		want  string
	}{
		{cobra.ExactArgs(1), nil, "group do takes 1 argument, got 0" + usage},
		{cobra.ExactArgs(2), []string{"x"}, "group do takes 2 arguments, got 1" + usage},
		{cobra.MinimumNArgs(1), nil, "group do needs at least 1 argument, got 0" + usage},
		{cobra.MaximumNArgs(1), []string{"x", "y"}, "group do takes at most 1 argument, got 2" + usage},
		{cobra.RangeArgs(1, 2), nil, "group do takes 1 to 2 arguments, got 0" + usage},
		{cobra.NoArgs, []string{"x"}, `group do takes no argument, got "x"` + usage},
		{cobra.OnlyValidArgs, []string{"tcsh"}, `"tcsh" is not one of bash, zsh` + usage},
		{nil, []string{"--nosuch"}, "unknown flag: --nosuch"},
		{nil, []string{"-ax"}, "unknown flag: -x"},
		{nil, []string{"--num"}, "--num needs a value"},
		{nil, []string{"-an"}, "-n needs a value"},
		{nil, []string{"-n", "x"}, `invalid value "x" for --num: use a whole number`},
		{nil, []string{"--all=x"}, `invalid value "x" for --all: use true or false`},
		{nil, []string{"--all", "--one"}, "--all and --one cannot be used together"},
		{nil, nil, "its own error"},
	} {
		root := tree(tc.args)
		root.SetArgs(append([]string{"group", "do"}, tc.typed...))
		cmd, err := root.ExecuteC()
		if err == nil {
			t.Errorf("%q: no error", tc.typed)
			continue
		}
		if got := usageError(cmd, err).Error(); got != tc.want {
			t.Errorf("%q:\n got %q\nwant %q", tc.typed, got, tc.want)
		}
	}

	root := tree(nil)
	do, _, _ := root.Find([]string{"group", "do"})
	if err := do.MarkFlagRequired("num"); err != nil {
		t.Fatal(err)
	}
	root.SetArgs([]string{"group", "do"})
	cmd, err := root.ExecuteC()
	if want := "group do needs --num" + usage; err == nil || usageError(cmd, err).Error() != want {
		t.Errorf("a missing flag = %v, want %q", err, want)
	}
}
