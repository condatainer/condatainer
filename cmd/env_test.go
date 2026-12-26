package cmd

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/toolpath"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// An environment with no channel or pin of its own is no error, and standard output stays empty for a program that reads it.
func TestEnvListsOfNothing(t *testing.T) {
	if _, err := toolpath.Resolve("micromamba"); err != nil {
		t.Skipf("micromamba not available: %v", err)
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "conda-meta"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "conda-meta", "history"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("IN_CONDATAINER", "1")
	t.Setenv("CNT_CONDA_ROOT", root)
	for want, run := range map[string]envRunFunc{
		"No channels are configured": runEnvChannelsList,
		"No packages are pinned":     runEnvPinList,
	} {
		var out bytes.Buffer
		c := &cobra.Command{}
		c.SetOut(&out)
		said := captureFile(t, &os.Stderr, func() {
			if err := run(c, nil); err != nil {
				t.Error(err)
			}
		})
		if !strings.Contains(said, want) || out.Len() != 0 {
			t.Errorf("stderr %q, stdout %q; want %q on stderr only", said, out.String(), want)
		}
	}
}

// Help for a micromamba command is printed on the host and for a read-only environment, where the command itself is refused.
func TestEnvHelpNeedsNoEnvironment(t *testing.T) {
	t.Setenv("IN_CONDATAINER", "")
	t.Setenv("CNT_CONDA_ROOT", "")
	for _, c := range envCmd.Commands() {
		if !c.DisableFlagParsing {
			continue
		}
		for _, args := range [][]string{{"--help"}, {"samtools", "-h"}} {
			var out bytes.Buffer
			c.SetOut(&out)
			c.SetContext(t.Context())
			err := c.RunE(c, args)
			c.SetOut(nil)
			if err != nil || !strings.Contains(out.String(), "Usage:\n  condatainer env "+c.Name()) {
				t.Errorf("%s %v: error %v, printed %q", c.Name(), args, err, out.String())
			}
		}
		if err := c.RunE(c, []string{"--", "--help"}); err == nil {
			t.Errorf("%s -- --help is not a call for help, and must be refused here", c.Name())
		}
	}
}

// Micromamba reads the flags these commands declare, so each must be one of its own, with the same short form.
func TestEnvFlagsAreMicromambas(t *testing.T) {
	mm, err := toolpath.Resolve("micromamba")
	if err != nil {
		t.Skipf("micromamba not available: %v", err)
	}
	for _, c := range envCmd.Commands() {
		if !c.DisableFlagParsing {
			continue
		}
		operation := []string{c.Name(), "--help"}
		if c.Name() == "export" {
			operation = []string{"env", "export", "--help"}
		}
		help, err := exec.Command(mm, operation...).Output()
		if err != nil {
			t.Fatal(err)
		}
		c.LocalNonPersistentFlags().VisitAll(func(f *pflag.Flag) {
			want := `--` + f.Name + `\b`
			if f.Shorthand != "" {
				want = `-` + f.Shorthand + `, +` + want
			}
			if !regexp.MustCompile(want).Match(help) {
				t.Errorf("micromamba %s has no -%s, --%s", c.Name(), f.Shorthand, f.Name)
			}
		})
	}
}
