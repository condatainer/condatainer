package cmd

import (
	"bytes"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/utils/choice"
	"github.com/spf13/cobra"
)

// The set of a choice flag is what it accepts, what its help lists and what Tab offers.
func TestChoiceFlag(t *testing.T) {
	set := choice.Set{{Name: "public", Short: "p"}, {Name: "restricted"}}
	for _, tc := range []struct {
		args    []string
		initial string
		want    string
		refused bool
	}{
		{nil, "public", "public", false},
		{[]string{"--who", "P"}, "", "public", false},
		{[]string{"--who="}, "", "", false},
		{[]string{"--who="}, "public", "", true},
		{[]string{"--who", "zz"}, "", "", true},
	} {
		value, ran := tc.initial, false
		cmd := &cobra.Command{Use: "x", Run: func(*cobra.Command, []string) { ran = true }}
		choiceFlag(cmd, &value, "who", "", set, "Who can pull", "")
		cmd.SetArgs(tc.args)
		var printed bytes.Buffer
		cmd.SetOut(&printed)
		cmd.SetErr(io.Discard)
		err := cmd.Execute()
		if tc.refused {
			if err == nil || ran || !strings.Contains(err.Error(), "--who") || !strings.Contains(err.Error(), set.String()) {
				t.Errorf("%v: err = %v, ran = %v, want the flag and its choices", tc.args, err, ran)
			}
			if printed.Len() != 0 {
				t.Errorf("%v: the usage follows the error: %s", tc.args, printed.String())
			}
			continue
		}
		if read, _ := cmd.Flags().GetString("who"); err != nil || value != tc.want || read != tc.want {
			t.Errorf("%v: value = %q, GetString = %q, %v, want %q", tc.args, value, read, err, tc.want)
		}
		if usage := cmd.Flags().Lookup("who").Usage; !strings.Contains(usage, set.String()) {
			t.Errorf("help %q does not list the choices", usage)
		}
		complete, ok := cmd.GetFlagCompletionFunc("who")
		if !ok {
			t.Fatal("the flag is not completed")
		}
		if got, _ := complete(cmd, nil, ""); !slices.Equal(got, set.Names()) {
			t.Errorf("Tab offers %v, want %v", got, set.Names())
		}
	}
}

func TestChoiceListFlag(t *testing.T) {
	var got []string
	cmd := &cobra.Command{Use: "x"}
	choiceListFlag(cmd, &got, "type", "t", choice.Of("os", "app", "data"), "Types")
	for _, text := range []string{"app, OS", "app"} {
		if err := cmd.Flags().Set("type", text); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(got, []string{"app", "os"}) {
		t.Errorf("values = %v, want app and os once each", got)
	}
	for _, text := range []string{"", "app,", "env"} {
		if err := cmd.Flags().Set("type", text); err == nil {
			t.Errorf("--type %q was accepted", text)
		}
	}

	complete, _ := cmd.GetFlagCompletionFunc("type")
	for typed, want := range map[string][]string{"": {"os", "app", "data"}, "app,d": {"app,os", "app,data"}} {
		if out, _ := complete(cmd, nil, typed); !slices.Equal(out, want) {
			t.Errorf("completion of %q = %v, want %v", typed, out, want)
		}
	}
}
