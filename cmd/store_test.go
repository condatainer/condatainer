package cmd

import (
	"io"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

// A command that writes to a store names its layer, and says which there are.
func TestStoreWritersRequireALayer(t *testing.T) {
	const address = "star/2.7@aaaa"
	defer func(old bool) { utils.YesMode = old }(utils.YesMode)
	utils.YesMode = true
	for name, tc := range map[string]struct {
		cmd  *cobra.Command
		args []string
	}{
		"add": {newStoreAddCmd(), []string{"star.sqf"}}, "use": {newStoreUseCmd(), []string{address}},
		"remove": {newStoreRemoveCmd(), []string{address}}, "gc --json -y": {newStoreGCCmd(), []string{"--json"}},
	} {
		tc.cmd.SetArgs(tc.args)
		tc.cmd.SetErr(io.Discard)
		if err := tc.cmd.Execute(); err == nil || err.Error() != "--layer is required: "+config.LayerChoices.String() {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// No layer is every layer, an unknown one is an error, and a known one keeps only its directories.
func TestStoreLayerDirs(t *testing.T) {
	if dirs, err := storeLayerDirs(""); dirs != nil || err != nil {
		t.Errorf("no layer: %v, %v, want nil", dirs, err)
	}
	if _, err := storeLayerDirs("nowhere"); err == nil {
		t.Error("an unknown layer was accepted")
	}
	dirs, err := storeLayerDirs("u")
	if err != nil || len(dirs) == 0 {
		t.Fatalf("user: %v, %v", dirs, err)
	}
	for _, dir := range dirs {
		if config.ClassifyDataDir(dir) != config.LayerUser {
			t.Errorf("%s is not in the user layer", dir)
		}
	}
	if _, err := scanToValidate("star/0", dirs); err == nil || !strings.HasPrefix(err.Error(), "user layer: ") {
		t.Errorf("err = %v, want it to name the layer", err)
	}
}
