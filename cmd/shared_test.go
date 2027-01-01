package cmd

import (
	"errors"
	"fmt"
	"github.com/condatainer/condatainer/internal/runtime/container"
	"github.com/condatainer/condatainer/internal/runtime/mount"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	artifactcache "github.com/condatainer/condatainer/internal/artifact/cache"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

// MatchesOrAliasWithText matches against a name and a description: AND terms may be
// split across the two, while anchored patterns still match the name on its own.
func TestMatchesOrAliasWithText(t *testing.T) {
	const (
		name        = "grch38/cellranger/2024-A"
		description = "Cell Ranger GRCh38 2024-A index"
	)

	cases := []struct {
		desc        string
		terms       []string
		name        string
		description string
		want        bool
	}{
		{"term in name only", []string{"cellranger"}, name, description, true},
		{"term in description only", []string{"index"}, name, description, true},
		{"AND split across both fields", []string{"cellranger", "index"}, name, description, true},
		{"AND with one term absent", []string{"cellranger", "bowtie"}, name, description, false},
		{"AND both terms in description", []string{"cell", "ranger"}, name, description, true},
		{"no term matches", []string{"salmon"}, name, description, false},
		{"empty description falls back to name", []string{"index"}, name, "", false},
		{"empty description still matches name", []string{"cellranger"}, name, "", true},
		// "*server" compiles to ^.*server$, which a name+description concatenation
		// would no longer satisfy.
		{"anchored wildcard matches name", []string{"*server"}, "ubuntu24/code-server", "Code Server IDE in the browser", true},
	}

	for _, tc := range cases {
		t.Run(tc.desc, func(t *testing.T) {
			q := NewSearchQuery(normalizeFilters(tc.terms), nil)
			if got := q.MatchesOrAliasWithText(tc.name, "", tc.description); got != tc.want {
				t.Errorf("MatchesOrAliasWithText(%q, \"\", %q) with terms %v = %v, want %v",
					tc.name, tc.description, tc.terms, got, tc.want)
			}
		})
	}
}

// An empty query matches everything, with or without a description.
func TestMatchesOrAliasWithText_EmptyQuery(t *testing.T) {
	q := NewSearchQuery(nil, nil)
	if !q.MatchesOrAliasWithText("anything", "", "") {
		t.Error("empty query should match every entry")
	}
}

// One full name makes every term a full name, in any place.
func TestSeveralTermsAreFullNamesWhenOneIs(t *testing.T) {
	known := func(term string) bool { return term == "star/2.7" }
	for _, tc := range []struct {
		terms []string
		want  SearchMode
	}{
		{[]string{"star/2.7", "lima/3"}, SearchModeExact},
		{[]string{"lima/3", "star/2.7"}, SearchModeExact},
		{[]string{"star", "2.7"}, SearchModeAnd},
	} {
		if got := NewSearchQuery(tc.terms, known).Mode; got != tc.want {
			t.Errorf("%v: mode = %v, want %v", tc.terms, got, tc.want)
		}
	}
}

// writeInstalledImages puts files that are not valid images in the images
// directory, so a completion that opens an image fails to see them as OS layers.
func writeInstalledImages(t *testing.T, names ...string) {
	t.Helper()
	dir, err := config.GetWritableImagesDir()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("not an image"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Remove(path) })
	}
}

// Completion offers the default distro's short name for every image named under
// it, from the directory listing alone.
func TestOverlayChoicesDistroAlias(t *testing.T) {
	t.Chdir(t.TempDir())
	writeInstalledImages(t, "ubuntu24--base.sqf", "ubuntu24--r--4.6.1.sqf", "fastp--1.1.0.sqf")

	got, _ := overlayChoices(false, true, "")
	want := []string{"base", "fastp/1.1.0", "r/4.6.1", "ubuntu24/base", "ubuntu24/r/4.6.1"}
	if !slices.Equal(got, want) {
		t.Errorf("overlayChoices = %v, want %v", got, want)
	}

	got, _ = overlayChoices(false, true, "r/")
	if want := []string{"r/4.6.1"}; !slices.Equal(got, want) {
		t.Errorf("overlayChoices(prefix r/) = %v, want %v", got, want)
	}
}

// A completion without aliases lists the installed names only.
func TestOverlayChoicesWithoutAliases(t *testing.T) {
	t.Chdir(t.TempDir())
	writeInstalledImages(t, "ubuntu24--base.sqf", "fastp--1.1.0.sqf")

	got, _ := overlayChoices(false, false, "")
	want := []string{"fastp/1.1.0", "ubuntu24/base"}
	if !slices.Equal(got, want) {
		t.Errorf("overlayChoices = %v, want %v", got, want)
	}
}

// Installed names open the picker. Files alone do not.
func TestOverlayChoicesOpensThePickerForNames(t *testing.T) {
	t.Chdir(t.TempDir())
	writeInstalledImages(t, "fastp--1.1.0.sqf")
	if err := os.WriteFile("env.img", nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for word, want := range map[string]bool{"": true, "fa": true, "en": false, "./": false} {
		if _, directive := overlayChoices(true, true, word); (directive&directivePicker != 0) != want {
			t.Errorf("%q: picker = %v, want %v", word, !want, want)
		}
	}
}

// Standing in a project, completion offers its pinned names, aliased under the
// project's distro, whether or not anything is installed.
func TestOverlayChoicesOffersProjectPins(t *testing.T) {
	root := newProject(t)
	l := lock.New()
	l.Pins["fastp/1.1.0"] = pinOf(vendorArtifact(t, root, "fastp/1.1.0", "echo fastp\n"))
	l.Pins["rocky9/r/4.6.1"] = pinOf(vendorArtifact(t, root, "rocky9/r/4.6.1", "echo r\n"))
	l.Pins[lock.BaseKey] = pinOf(vendorArtifact(t, root, "rocky9/base", "echo base\n"))
	if err := lock.Publish(root, l); err != nil {
		t.Fatal(err)
	}
	writeInstalledImages(t, "fastp--1.1.0.sqf", "ubuntu24--base.sqf")

	cacheBefore := cacheFileState(t)
	got, _ := overlayChoices(false, true, "")
	want := []string{"fastp/1.1.0", "r/4.6.1", "rocky9/r/4.6.1", "ubuntu24/base"}
	if !slices.Equal(got, want) {
		t.Errorf("overlayChoices = %v, want %v", got, want)
	}
	if cacheAfter := cacheFileState(t); cacheAfter != cacheBefore {
		t.Errorf("completion changed the cache file: %q before, %q after", cacheBefore, cacheAfter)
	}
}

// cacheFileState describes the user cache file as it stands: absent, or its size and mtime.
func cacheFileState(t *testing.T) string {
	t.Helper()
	dir, err := config.GetWritableCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, artifactcache.FileName))
	if os.IsNotExist(err) {
		return "absent"
	}
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%d bytes, %s", info.Size(), info.ModTime().Format(time.RFC3339Nano))
}

// Pins belong to launching: a push completes what is installed.
func TestOverlayChoicesWithoutAliasesIgnoresProjectPins(t *testing.T) {
	root := newProject(t)
	l := lock.New()
	l.Pins["fastp/1.1.0"] = pinOf(vendorArtifact(t, root, "fastp/1.1.0", "echo fastp\n"))
	if err := lock.Publish(root, l); err != nil {
		t.Fatal(err)
	}
	writeInstalledImages(t, "star--2.7.11b.sqf")

	got, _ := overlayChoices(false, false, "")
	if want := []string{"star/2.7.11b"}; !slices.Equal(got, want) {
		t.Errorf("overlayChoices = %v, want %v", got, want)
	}
}

// A configured bind or CNT_BIND is filled in where the container starts. One that cannot be is skipped with a warning.
func TestConfigBinds(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CNT_T_DIR", dir)
	t.Setenv("CNT_T_UNSET", "")
	os.Unsetenv("CNT_T_UNSET")
	t.Setenv("CNT_CONFIG_BIND", "")
	t.Setenv(container.EnvBind, strings.Join([]string{
		"${CNT_T_DIR}::ro", "$CNT_T_DIR:/x", "$CNT_T_UNSET:/y", dir + ":ro", "/no/such/cnt-path"}, "|"))

	var got []string
	warned, _ := stderrOf(t, func() error { got = configBinds(); return nil })
	if want := []string{dir + ":" + dir + ":ro", dir + ":/x"}; !slices.Equal(got, want) {
		t.Errorf("binds = %q, want %q", got, want)
	}
	for _, want := range []string{"$CNT_T_UNSET is not set", `"ro" is not absolute`, "/no/such/cnt-path not found"} {
		if !strings.Contains(warned, want) {
			t.Errorf("warnings lack %q:\n%s", want, warned)
		}
	}
}

// A --bind that is no bind is refused, and a $ in one is part of the path.
func TestFlagBinds(t *testing.T) {
	got, err := flagBinds([]string{"/a$B::ro", "rel:/x"})
	if want := []string{"/a$B:/a$B:ro", "rel:/x"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("flagBinds = %q, %v, want %q", got, err, want)
	}
	if _, err := flagBinds([]string{"/a", "/src:ro"}); !errors.Is(err, mount.ErrBind) || !strings.Contains(err.Error(), "/src:ro") {
		t.Errorf("err = %v, want /src:ro refused", err)
	}
}

func TestCheckFlagEnv(t *testing.T) {
	if err := checkFlagEnv([]string{"A=1", "B=", "C=x=y", ""}); err != nil {
		t.Errorf("err = %v, want all accepted", err)
	}
	for _, bad := range []string{"FOO", "=1"} {
		if err := checkFlagEnv([]string{"A=1", bad}); !errors.Is(err, errNotEnvSetting) || !strings.Contains(err.Error(), bad) {
			t.Errorf("--env %s: err = %v, want it refused by name", bad, err)
		}
	}
}

func TestRefuseApptainerFlags(t *testing.T) {
	for flag, want := range map[string]error{
		"--no-eval": errNoEval, "--no-eval=true": errNoEval, "--compat": errCompat, "--compat=1": errCompat,
		"--fakeroot": errFakeroot, "--fakeroot=true": errFakeroot, "-f": errFakeroot, "-fc": errFakeroot,
		"--no-eval=false": nil, "--compat=false": nil, "--fakeroot=false": nil, "--fusemount=x": nil, "--no-env=FOO": nil,
	} {
		if err := refuseApptainerFlags([]string{"--nv", flag}); err != want {
			t.Errorf("%s: err = %v, want %v", flag, err, want)
		}
	}
}

// Every command with --layer or --source completes it.
func TestLayerAndSourceFlagCompletion(t *testing.T) {
	var check func(*cobra.Command)
	check = func(cmd *cobra.Command) {
		for _, name := range []string{"layer", "source"} {
			if cmd.Flags().Lookup(name) == nil {
				continue
			}
			if _, ok := cmd.GetFlagCompletionFunc(name); !ok {
				t.Errorf("%s does not complete --%s", cmd.CommandPath(), name)
			}
		}
		for _, sub := range cmd.Commands() {
			check(sub)
		}
	}
	check(rootCmd)
}

// Each argument completes its own kinds of file, a new file only its folder, and nothing follows the last one.
func TestCompleteFileArgs(t *testing.T) {
	const files, dirs, none = cobra.ShellCompDirectiveFilterFileExt, cobra.ShellCompDirectiveFilterDirs, cobra.ShellCompDirectiveNoFileComp
	complete := completeFileArgs(sqfExts, nil)
	for i, want := range []struct {
		exts      []string
		directive cobra.ShellCompDirective
	}{{sqfExts, files}, {nil, dirs}, {nil, none}} {
		got, directive := complete(nil, make([]string, i), "")
		if directive != want.directive || !slices.Equal(got, want.exts) {
			t.Errorf("argument %d: got %v (%d), want %v (%d)", i+1, got, directive, want.exts, want.directive)
		}
	}
}

// Tab offers only extensions that the command it completes then accepts.
func TestCompletedExtensionsAreAccepted(t *testing.T) {
	for _, tc := range []struct {
		name     string
		exts     []string
		accepted func(string) bool
	}{
		{"imgExts", imgExts, utils.IsImg},
		{"sqfExts", sqfExts, utils.IsSqf},
		{"condaFileExts", condaFileExts, utils.IsCondaFile},
		{"recipeFileExts", recipeFileExts, isExternalBuildFile},
	} {
		for _, ext := range tc.exts {
			if !tc.accepted("a." + ext) {
				t.Errorf("%s offers .%s, which is refused", tc.name, ext)
			}
		}
	}
}
