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
	t.Setenv("CNT_LEVEL", "1")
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

// Micromamba would leave the pip packages out of an explicit list.
func TestEnvExportListsPipPackages(t *testing.T) {
	if _, err := toolpath.Resolve("micromamba"); err != nil {
		t.Skipf("micromamba not available: %v", err)
	}
	root := t.TempDir()
	for name, text := range map[string]string{
		"conda-meta/history":                                         "",
		"conda-meta/python-3.12-0.json":                              `{"name":"python","version":"3.12","build_string":"0","channel":"conda-forge","subdir":"linux-64","url":"https://x/conda-forge/linux-64/python-3.12-0.conda","sha256":"` + strings.Repeat("ab", 32) + `"}`,
		"lib/python3.12/site-packages/cowsay-6.1.dist-info/METADATA": "Name: cowsay\nVersion: 6.1\n",
	} {
		file := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CNT_LEVEL", "1")
	t.Setenv("CNT_CONDA_ROOT", root)
	link := "https://x/conda-forge/linux-64/python-3.12-0.conda"
	for flag, want := range map[string]string{
		"explicit": "@CONDATAINER-EXPLICIT\n" + link + "#" + strings.Repeat("ab", 32) + "\npip cowsay==6.1\n",
		"no-build": "channels:\n  - conda-forge\ndependencies:\n  - python=3.12\n  - pip:\n      - cowsay==6.1\n",
	} {
		var out bytes.Buffer
		c := &cobra.Command{}
		c.SetOut(&out)
		addExportFormatFlags(c)
		if err := c.Flags().Set(flag, "true"); err != nil {
			t.Fatal(err)
		}
		if err := runEnvExport(c, nil); err != nil || out.String() != want {
			t.Errorf("--%s: %v, printed %q, want %q", flag, err, out.String(), want)
		}
	}
}

// Help for a micromamba command is printed on the host and for a read-only environment, where the command itself is refused.
func TestEnvHelpNeedsNoEnvironment(t *testing.T) {
	t.Setenv("CNT_LEVEL", "")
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
		help, err := exec.Command(mm, c.Name(), "--help").Output()
		if err != nil {
			t.Fatal(err)
		}
		c.LocalNonPersistentFlags().VisitAll(func(f *pflag.Flag) {
			if f.Hidden {
				return
			}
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

func TestEnvRefusesAnotherEnvironment(t *testing.T) {
	command := func(name string) *cobra.Command {
		c, _, err := envCmd.Find([]string{name})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	for _, tc := range []struct {
		name, args, refused string
	}{
		{"install", "--prefix /x zlib", "--prefix"},
		{"install", "--prefix=/x zlib", "--prefix"},
		{"install", "-p /x zlib", "--prefix"},
		{"install", "-yp/x zlib", "--prefix"},
		{"list", "-n other", "--name"},
		{"search", "-r /x zlib", "--root-prefix"},
		{"list", "--relocate-prefix /x", "--relocate-prefix"},
		{"update", "--rc-file x --all", "--rc-file"},
		{"clean", "--no-rc", "--no-rc"},
		{"install", "-cpytorch -y zlib", ""},
		{"install", "-fpins.yml", ""},
		{"install", "--no-pin zlib", ""},
		{"clean", "-p", ""},
		{"list", "-- -p", ""},
	} {
		err := refuseOtherEnvironment(command(tc.name), strings.Fields(tc.args))
		if (err != nil) != (tc.refused != "") || err != nil && !strings.Contains(err.Error(), tc.refused) {
			t.Errorf("%s %s: got %v, want refused %q", tc.name, tc.args, err, tc.refused)
		}
	}
}

// Tab offers the flags the help of a micromamba command lists, and no global flag of condatainer.
func TestEnvCompletionOffersNoGlobalFlag(t *testing.T) {
	for name, want := range map[string]bool{"list": false, "install": true} {
		c, _, err := envCmd.Find([]string{name})
		if err != nil {
			t.Fatal(err)
		}
		for _, flag := range []string{"debug", "quiet"} {
			if f := c.Flags().Lookup(flag); f == nil || !f.Hidden {
				t.Errorf("env %s offers --%s", name, flag)
			}
		}
		if f := c.Flags().Lookup("yes"); f == nil || f.Hidden == want {
			t.Errorf("env %s offers --yes: %v, want %v", name, f != nil && !f.Hidden, want)
		}
	}
}
