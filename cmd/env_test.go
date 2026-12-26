package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/toolpath"
	"github.com/spf13/cobra"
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
