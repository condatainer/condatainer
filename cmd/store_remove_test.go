package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/store"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

// With --json an entry that cannot be verified is only reported, and -y removes it.
func TestStoreRemoveUnverifiedJSON(t *testing.T) {
	defer func(old bool) { utils.YesMode = old }(utils.YesMode)
	root := t.TempDir()
	path := filepath.Join(root, store.DirName, "star--2.7@aaaaaaaaaaaa.sqf")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("not an overlay"), 0o644); err != nil {
		t.Fatal(err)
	}
	name, query, err := splitStoreAddress("star/2.7@aaaa", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		yes bool
		key string
	}{{false, `"would_remove"`}, {true, `"removed"`}} {
		utils.YesMode = tc.yes
		var out bytes.Buffer
		cmd := &cobra.Command{}
		cmd.SetOut(&out)
		if err := runStoreRemove(cmd, name, query, []string{root}, false, true); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), tc.key) {
			t.Errorf("yes=%v: document = %s, want %s", tc.yes, out.String(), tc.key)
		}
		if _, err := os.Stat(path); os.IsNotExist(err) != tc.yes {
			t.Errorf("yes=%v: stat = %v", tc.yes, err)
		}
	}
}
