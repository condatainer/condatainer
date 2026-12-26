package cmd

import (
	"testing"

	"github.com/spf13/cobra"
)

func TestOnePathBeforeDash(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		refused bool
	}{
		{nil, false},
		{[]string{"a.img"}, false},
		{[]string{"a.img", "--", "python", "numpy"}, false},
		{[]string{"--", "python", "numpy"}, false},
		{[]string{"a.img", "b.img"}, true},
		{[]string{"a.img", "python", "--", "numpy"}, true},
	} {
		c := &cobra.Command{Use: "create", Args: onePathBeforeDash, Run: func(*cobra.Command, []string) {}, SilenceUsage: true, SilenceErrors: true}
		c.SetArgs(tc.args)
		if tc.args == nil {
			c.SetArgs([]string{})
		}
		if err := c.Execute(); (err != nil) != tc.refused {
			t.Errorf("create %v: err = %v, want refused = %v", tc.args, err, tc.refused)
		}
	}
}
