package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/spf13/cobra"

	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/report"
	"github.com/condatainer/condatainer/internal/settings/settingstest"
	"github.com/condatainer/condatainer/internal/utils"
)

// --json never prompts, so an unanswered prompt is a no: it reports, and -y
// makes it act. Text output keeps its prompt.
func TestPreviewOnly(t *testing.T) {
	defer func(old bool) { utils.YesMode = old }(utils.YesMode)

	utils.YesMode = false
	if !previewOnly(true) {
		t.Error("--json acted with no -y")
	}
	if previewOnly(false) {
		t.Error("text output was a preview")
	}
	utils.YesMode = true
	if previewOnly(true) {
		t.Error("--json -y only previewed")
	}
}

// A full name selects one overlay, even when it is part of another name. Any
// other term selects every name that contains it.
func TestRemoveSelectsByFullNameOrPartOfAName(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"star--2.7.sqf", "star--2.7.1.sqf", "lima--2.13.0.sqf"} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	prevPaths, prevJSON, prevPreview, prevYes := config.GlobalDataPaths, removeJSON, removePreview, utils.YesMode
	t.Cleanup(func() {
		config.GlobalDataPaths, removeJSON, removePreview, utils.YesMode = prevPaths, prevJSON, prevPreview, prevYes
	})
	config.GlobalDataPaths.ImagesDirs = []string{dir}
	removeJSON, utils.YesMode = true, false

	for _, tc := range []struct {
		terms []string
		want  []string
	}{
		{[]string{"star/2.7"}, []string{"star/2.7"}},
		{[]string{"star/2.7", "lima/2.13.0"}, []string{"lima/2.13.0", "star/2.7"}},
		{[]string{"star"}, []string{"star/2.7", "star/2.7.1"}},
		{[]string{"im"}, []string{"lima/2.13.0"}},
		{[]string{"star", "7.1"}, []string{"star/2.7.1"}},
		{[]string{"star", "lima"}, nil},
	} {
		cmd := &cobra.Command{}
		var out bytes.Buffer
		cmd.SetOut(&out)
		if err := runRemove(cmd, tc.terms); err != nil {
			t.Fatalf("%v: %v", tc.terms, err)
		}
		var doc report.RemovalPlan
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
			t.Fatalf("%v: %v", tc.terms, err)
		}
		var got []string
		for _, r := range doc.WouldRemove {
			got = append(got, r.Name)
		}
		slices.Sort(got)
		if !slices.Equal(got, tc.want) {
			t.Errorf("remove %v selects %v, want %v", tc.terms, got, tc.want)
		}
	}
}

// Tab offers installed names or overlay files, never both, and only names of
// the layer with --layer. Names alone open the picker.
func TestCompleteRemove(t *testing.T) {
	t.Chdir(t.TempDir())
	settingstest.Override(t, "default_distro", "ubuntu24")
	writeInstalledImages(t, "star--2.7.sqf", "ubuntu24--igv.sqf")

	const none = cobra.ShellCompDirectiveNoFileComp
	const names = none | directivePicker
	const files = cobra.ShellCompDirectiveFilterFileExt
	for _, tc := range []struct {
		layer     string
		args      []string
		word      string
		want      []string // nil for files
		directive cobra.ShellCompDirective
	}{
		{"", nil, "", []string{"igv", "star/2.7", "ubuntu24/igv"}, names},
		{"", nil, "st", []string{"star/2.7"}, names},
		{"", nil, "env", nil, files},
		{"", nil, "./", nil, files},
		{"", nil, "/data/", nil, files},
		{"", []string{"star/2.7"}, "ig", []string{"igv"}, names},
		{"", []string{"star/2.7"}, "env", nil, none},
		{"", []string{"env.img"}, "", nil, files},
		{"cnt-root", nil, "st", []string{"star/2.7"}, names},
		{"cnt-root", nil, "env", nil, none},
		{"cnt-root", nil, "./", nil, none},
		{"nowhere", nil, "", nil, none},
	} {
		cmd := &cobra.Command{}
		cmd.Flags().String("layer", tc.layer, "")
		got, directive := completeRemove(cmd, tc.args, tc.word)
		if directive == files {
			got = nil // the extensions to filter by
		}
		if directive != tc.directive || !slices.Equal(got, tc.want) {
			t.Errorf("-l %q %v %q: got %v (%d), want %v (%d)", tc.layer, tc.args, tc.word, got, directive, tc.want, tc.directive)
		}
	}
}

// A removal takes the file and its .env sidecar; a preview only checks that it
// could and leaves both.
func TestRemoveOne(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "tool--1.sqf")
	for _, p := range []string{file, file + ".env"} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if reason, err := removeOne(removalItem{name: "tool/1", path: file}, true); reason != "" || err != nil {
		t.Fatalf("preview = %q, %v", reason, err)
	}
	if !utils.FileExists(file) || !utils.FileExists(file+".env") {
		t.Fatal("a preview removed a file")
	}
	if reason, err := removeOne(removalItem{name: "tool/1", path: file}, false); reason != "" || err != nil {
		t.Fatalf("removal = %q, %v", reason, err)
	}
	if utils.FileExists(file) || utils.FileExists(file+".env") {
		t.Error("the file or its sidecar is still there")
	}
}

// A file whose write bits are cleared is protected, not in use.
func TestRemoveOneKeepsAWriteProtectedFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write anywhere")
	}
	file := filepath.Join(t.TempDir(), "tool--1.sqf")
	if err := os.WriteFile(file, []byte("x"), 0o444); err != nil {
		t.Fatal(err)
	}
	reason, err := removeOne(removalItem{name: "tool/1", path: file}, false)
	if reason != report.KeptProtected || !utils.FileExists(file) {
		t.Errorf("reason = %q, file there = %v, want it kept as protected", reason, utils.FileExists(file))
	}
	if got := keptReason(file, err); got != "it is write-protected; chmod +w to allow changes" {
		t.Errorf("reason reads %q", got)
	}
}

func TestRemoveRefusals(t *testing.T) {
	near, far := t.TempDir(), t.TempDir()
	for _, p := range []string{filepath.Join(near, "star--2.7.sqf"), filepath.Join(far, "star--2.7.sqf"), filepath.Join(far, "lima--2.sqf")} {
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	prevPaths, prevYes, prevJSON := config.GlobalDataPaths, utils.YesMode, removeJSON
	t.Cleanup(func() { config.GlobalDataPaths, utils.YesMode, removeJSON = prevPaths, prevYes, prevJSON })
	config.GlobalDataPaths.ImagesDirs = []string{near, far}
	utils.YesMode, removeJSON = true, false

	for _, tc := range []struct {
		args []string
		want error
	}{
		{[]string{"nosuch"}, errNoInstalledMatch},
		{[]string{"./star"}, errNotOverlayFile},
		{[]string{near}, errNotOverlayFile},
		{[]string{"."}, errNotOverlayFile},
		{[]string{"/2.8"}, errNoInstalledMatch},
		{[]string{"a.sqf", "star"}, errFilesAndNames},
		{[]string{"star", "2.7"}, errSeveralLayers},
	} {
		if err := runRemove(&cobra.Command{}, tc.args); !errors.Is(err, tc.want) {
			t.Errorf("remove %v: err = %v, want %v", tc.args, err, tc.want)
		}
	}
	scoped := &cobra.Command{}
	scoped.Flags().String("layer", "user", "")
	if err := runRemove(scoped, []string{"a.sqf"}); !errors.Is(err, errLayerWithFiles) {
		t.Errorf("a file with --layer: err = %v, want %v", err, errLayerWithFiles)
	}
	// The overlay that is installed goes, and the missing one still fails the command.
	if err := runRemove(&cobra.Command{}, []string{"lima/3", "lima/2"}); err == nil || utils.FileExists(filepath.Join(far, "lima--2.sqf")) {
		t.Errorf("err = %v, want lima/2 removed and lima/3 reported", err)
	}
}

func TestRemoveOneKeepsWhatIsInAReadOnlyDirectory(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "tool--1.sqf")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o755) //nolint:errcheck
	if os.Geteuid() == 0 {
		t.Skip("root can write anywhere")
	}

	if reason, _ := removeOne(removalItem{name: "tool/1", path: file}, false); reason != report.KeptProtected {
		t.Errorf("reason = %q, want protected", reason)
	}
	if !utils.FileExists(file) {
		t.Error("a protected file was removed")
	}
}

// A preview writes would_remove, a real run removed. Anything
// kept fails the command, a name that is not installed too.
func TestFinishOverlayRemoval(t *testing.T) {
	defer func(j, d bool) { removeJSON, removePreview = j, d }(removeJSON, removePreview)
	removed := []report.Removed{{Overlay: report.Overlay{Name: "tool/1"}}}
	cmd := &cobra.Command{}

	for _, tc := range []struct {
		preview bool
		want    string
	}{{false, "removed"}, {true, "would_remove"}} {
		removeJSON, removePreview = true, tc.preview
		var out bytes.Buffer
		cmd.SetOut(&out)
		if err := finishOverlayRemoval(cmd, removed, nil); err != nil {
			t.Fatal(err)
		}
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		if _, ok := doc[tc.want]; !ok || len(doc) != 4 {
			t.Errorf("preview=%v: keys = %v, want %q", tc.preview, keysOf(doc), tc.want)
		}
	}

	removeJSON, removePreview = true, false
	cmd.SetOut(&bytes.Buffer{})
	if err := finishOverlayRemoval(cmd, nil, []report.Kept{{Reason: report.KeptNotFound}}); err == nil {
		t.Error("a name that is not installed did not fail the command")
	}
	if err := finishOverlayRemoval(cmd, nil, []report.Kept{{Reason: report.KeptInUse}}); err == nil {
		t.Error("an overlay in use did not fail the command")
	}
}

func keysOf(m map[string]json.RawMessage) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}
