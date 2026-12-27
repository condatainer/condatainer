package cmd

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/condatainer/condatainer/internal/build"
	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/conda"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/lifecycle"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/settings"
	"github.com/condatainer/condatainer/internal/settings/settingstest"
	"github.com/condatainer/condatainer/internal/testenv"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func TestSolveCreateNameExactThenBaseThenConda(t *testing.T) {
	root := t.TempDir()
	write := func(rel string) {
		path := filepath.Join(root, "recipes", filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(testenv.Recipe(rel, "#DESC:test\n")), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("hello/1.0") // exact name must outrank ubuntu24/hello/1.0
	write("ubuntu24/hello/1.0")
	write("ubuntu24/simple-os.def")        // zero-slash shortcut
	write("ubuntu24/versioned-os/1.0.def") // one-slash shortcut

	oldSources := config.Global.Sources
	config.Global.Sources = []catalog.Spec{{Name: "test", Base: root}}
	settingstest.Override(t, "default_distro", "ubuntu24")
	// No channels: the Conda-search gate must not make network calls in a
	// case it can already answer, or when nothing satisfiable to report is
	// possible either way.
	settingstest.OverrideList(t, "channels")
	config.ResetCatalog()
	t.Cleanup(func() {
		config.Global.Sources = oldSources
		config.ResetCatalog()
	})

	for _, tc := range []struct {
		input, want string
		expanded    bool
	}{
		{"hello/1.0", "hello/1.0", false},
		{"simple-os", "ubuntu24/simple-os", true},
		{"versioned-os/1.0", "ubuntu24/versioned-os/1.0", true},
		{"bioconda::samtools/1.21", "bioconda::samtools/1.21", false},
		{"already/deep/1.0", "already/deep/1.0", false},
	} {
		got, expanded, err := solveCreateName(context.Background(), tc.input)
		if err != nil {
			t.Errorf("solveCreateName(%q) unexpected error: %v", tc.input, err)
			continue
		}
		if got != tc.want || expanded != tc.expanded {
			t.Errorf("solveCreateName(%q) = (%q, %v), want (%q, %v)",
				tc.input, got, expanded, tc.want, tc.expanded)
		}
	}

	// A name no source answers and no configured channel carries is refused, with a version or without.
	for _, name := range []string{"nonexistent-bare-pkg", "samtools/1.21"} {
		if _, _, err := solveCreateName(context.Background(), name); !errors.Is(err, build.ErrNoPackage) {
			t.Errorf("solveCreateName(%q, no catalog entry, no channels) error = %v, want build.ErrNoPackage", name, err)
		}
	}
}

// listConda makes conda's channels list the given versions for each package, and no other package, for one test.
func listConda(t *testing.T, listed map[string][]string) {
	t.Helper()
	old := conda.Versions
	conda.Versions = func(_ context.Context, name string) ([]string, error) {
		if v, ok := listed[name]; ok {
			return v, nil
		}
		return nil, conda.ErrNoPackage
	}
	t.Cleanup(func() { conda.Versions = old })
}

// A name goes to conda's channels once the sources have not answered it. A miss names no package, so the caller adds the name typed.
func TestSolveCondaName(t *testing.T) {
	listConda(t, map[string][]string{"adaflow": {"v0.0.2", "v0.0.1"}, "fermi2": {"r204", "r190", "r170"}})

	for _, tc := range []struct {
		name, want string
		err        error
	}{
		{"adaflow", "adaflow/v0.0.2", nil},
		{"adaflow/0", "adaflow/v0.0.2", nil},
		{"adaflow/v0.0.1", "adaflow/v0.0.1", nil},
		{"fermi2/r190", "fermi2/r190", nil},
		{"fermi2 min=r190", "fermi2/r204", nil},
		{"adaflow/1", "", conda.ErrNoRelease},
		{"adaflow min=5", "", conda.ErrNoRelease},
		{"fermi2", "", conda.ErrNoRelease},
		{"nothing", "", build.ErrNoPackage},
		{"grch38/genome/gencode/47", "", nil},
	} {
		got, err := solveCondaName(context.Background(), tc.name)
		if got != tc.want || !errors.Is(err, tc.err) || (tc.err != nil) != condaMiss(err) {
			t.Errorf("solveCondaName(%q) = %q, %v; want %q, %v", tc.name, got, err, tc.want, tc.err)
		}
	}

	conda.Versions = func(context.Context, string) ([]string, error) { return nil, errors.New("network down") }
	if got, err := solveCondaName(context.Background(), "adaflow"); got != "" || !errors.Is(err, errCondaSearch) || !condaMiss(err) {
		t.Errorf("solveCondaName with a failed search = %q, %v; want errCondaSearch", got, err)
	}
}

// ensure that every compress option declared in config is registered as a
// flag on the create command.  This guards against drift when new options are
// added.
// A flag nobody classified is one a submitted build might silently drop.
func TestEveryCreateFlagHasAJobRule(t *testing.T) {
	createCmd.LocalFlags().VisitAll(func(f *pflag.Flag) {
		// Cobra adds help itself, when a command first runs.
		if _, ok := createJobRules[f.Name]; !ok && !compFlagNames[f.Name] && f.Name != "help" {
			t.Errorf("--%s has no entry in createJobRules: say whether a submitted build repeats it", f.Name)
		}
	})
	for name := range createJobRules {
		if createCmd.LocalFlags().Lookup(name) == nil {
			t.Errorf("createJobRules lists --%s, which create does not have", name)
		}
	}
}

func TestCreateFlagsForCompressOptions(t *testing.T) {
	for _, opt := range build.CompressOptions {
		if createCmd.Flags().Lookup(opt.Name) == nil {
			t.Errorf("create command missing flag for compression option %q", opt.Name)
		}
	}
}

func TestRecipeCommandsHaveRepeatableSourceFlag(t *testing.T) {
	for _, cmd := range []*cobra.Command{searchCmd, createCmd} {
		flag := cmd.Flags().Lookup("source")
		if flag == nil {
			t.Errorf("%s command has no --source flag", cmd.Name())
			continue
		}
		if flag.Value.Type() != "stringArray" {
			t.Errorf("%s --source type = %q, want stringArray", cmd.Name(), flag.Value.Type())
		}
		if flag.Shorthand != "s" {
			t.Errorf("%s --source shorthand = %q, want %q", cmd.Name(), flag.Shorthand, "s")
		}
	}
}

func TestSourceHandleCompletion(t *testing.T) {
	oldSources := config.Global.Sources
	config.Global.Sources = []catalog.Spec{
		{Name: "site", Base: "/site"},
		{Name: "lab", Base: "/lab"},
		{Name: "cnt", Base: "/cnt"},
	}
	t.Cleanup(func() { config.Global.Sources = oldSources })

	got, directive := sourceHandleCompletion(searchCmd, nil, "s")
	if directive != cobra.ShellCompDirectiveNoFileComp || len(got) != 1 || got[0] != "site" {
		t.Fatalf("completion = %v, %v", got, directive)
	}
}

// Two compression flags in one command are refused, and one sets the stored arguments.
func TestCompressionFlagsAreExclusive(t *testing.T) {
	fs := pflag.NewFlagSet("t", pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	for _, opt := range build.CompressOptions {
		settings.AddSwitch(fs, "build.compress_args", opt.Name, opt.Name)
	}
	first, second := build.CompressOptions[0], build.CompressOptions[1]
	if err := fs.Parse([]string{"--" + first.Name}); err != nil {
		t.Fatal(err)
	}
	if got := build.CompressArgs(); got != first.Args {
		t.Errorf("CompressArgs = %q, want %q", got, first.Args)
	}
	if err := fs.Parse([]string{"--" + second.Name}); err == nil {
		t.Error("two compression flags were accepted")
	}
}

// --name picks the target; --file must not quietly replace it with a prefix
// derived from the filename. The mode dispatch tests --prefix first, so a
// derived prefix used to make the --name branch unreachable.
func TestDerivePrefixFromFile(t *testing.T) {
	cases := []struct {
		name             string
		file, prefix, nm string
		want             string
	}{
		{"file alone derives a prefix", "environment.yml", "", "", "environment"},
		{"name wins over the filename", "environment.yml", "", "myenv", ""},
		{"explicit prefix is kept", "environment.yml", "/images/x", "", ""},
		{"no file, nothing to derive", "", "", "", ""},
		{"path keeps its directory", "/tmp/envs/build.sh", "", "", "/tmp/envs/build"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := derivePrefixFromFile(tc.file, tc.prefix, tc.nm); got != tc.want {
				t.Errorf("derivePrefixFromFile(%q, %q, %q) = %q, want %q",
					tc.file, tc.prefix, tc.nm, got, tc.want)
			}
		})
	}
}

// A package without --name or --prefix names its overlay, so it follows the name rule. Only a version range is told where to go.
func TestCheckPackageArg(t *testing.T) {
	for _, arg := range []string{"samtools", "python=3.12", "samtools--1.22", "grch38/genome/gencode", "bioconda::star/2.7.11b"} {
		if err := checkPackageArg(arg); err != nil {
			t.Errorf("checkPackageArg(%q): %v", arg, err)
		}
	}
	for arg, ranged := range map[string]bool{
		"python>=3.10": true, "python<3.12": true, "python==3.12": true, "python~=3.10": true,
		"python=3.10,<3.12": true, "conda-forge::python>=3.10": true, "samtools@1.22": false, "python/3.12.*": false,
	} {
		err := checkPackageArg(arg)
		if !errors.Is(err, module.ErrInvalidName) {
			t.Errorf("checkPackageArg(%q) = %v, want an invalid name", arg, err)
			continue
		}
		if got := strings.Contains(err.Error(), "-n or -p"); got != ranged {
			t.Errorf("checkPackageArg(%q) = %q, advises -n or -p: %v, want %v", arg, err, got, ranged)
		}
	}
}

func TestNameWinsOverTheScriptTarget(t *testing.T) {
	prevName, prevPrefix := createName, createPrefix
	t.Cleanup(func() { createName, createPrefix = prevName, prevPrefix })
	createName, createPrefix = "demo/named", ""

	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"one.sh": "#!/usr/bin/env bash\n#TYPE: data\n#TARGET: demo/one\necho > \"$CNT_BUILD_PREFIX/x\"\n"})
	bo, err := build.FromExternalSource(build.PlanOnly(t.Context()), filepath.Join(dir, "demo--named"),
		filepath.Join(dir, "one.sh"), false, dir, false, sourceBuildOptions()...)
	if err != nil {
		t.Fatal(err)
	}
	if got := bo.NameVersion(); got != "demo/named" {
		t.Errorf("name = %q, want demo/named", got)
	}
}

// Restoring a project from a lockfile recreates the names the catalog uses, and
// a data image is several levels deep. The name has to survive the round trip
// through the filename, which is what the depth limit used to be guarding.
func TestNormalizedTargetNameKeepsDepth(t *testing.T) {
	prev := createName
	t.Cleanup(func() { createName = prev })

	for _, want := range []string{
		"myenv",
		"samtools/1.23.1",
		"grch38/star/2.7.11b/gencode47-101",
	} {
		createName = want
		got := normalizedTargetName()
		if got != want {
			t.Errorf("normalizedTargetName() = %q, want %q", got, want)
		}
		// / becomes -- on the way to a filename, and back on the way in.
		roundTrip := module.Normalize(strings.ReplaceAll(got, "/", "--"))
		if roundTrip != want {
			t.Errorf("round trip through filename = %q, want %q", roundTrip, want)
		}
	}
}

func TestResolvePrefix(t *testing.T) {
	images := filepath.Join(t.TempDir(), "images")
	prev := config.GlobalDataPaths
	config.GlobalDataPaths.ImagesDirs = []string{images}
	t.Cleanup(func() { config.GlobalDataPaths = prev })
	elsewhere := t.TempDir()
	targeted := filepath.Join(elsewhere, "build.sh")
	if err := os.WriteFile(targeted, []byte("#!/usr/bin/env bash\n#TARGET: star/2.7\necho hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	targetedDef := filepath.Join(elsewhere, "tool.def")
	if err := os.WriteFile(targetedDef, []byte("#TARGET: ubuntu24/tool\nBootstrap: docker\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		desc        string
		prefix, own string // own is --name
		file        string
		want        string // resolved prefix, "" meaning unchanged
		note, err   bool
	}{
		{"plain basename", filepath.Join(elsewhere, "custom"), "", "", "", false, false},
		{"a trailing .sqf names the same file", filepath.Join(elsewhere, "custom.sqf"), "", "", filepath.Join(elsewhere, "custom"), false, false},
		{"a trailing .sqf in an images dir", filepath.Join(images, "star--2.7.sqf"), "star/2.7", "", filepath.Join(images, "star--2.7"), false, false},
		{"-- is read as /", filepath.Join(elsewhere, "a--b"), "", "", "", true, false},
		{"= is spelled as the file it names", filepath.Join(elsewhere, "foo=1"), "", "", filepath.Join(elsewhere, "foo--1"), true, false},
		{"a name leaves the path alone", filepath.Join(elsewhere, "foo=1"), "star/2.7", "", "", false, false},
		{"a #TARGET: leaves the path alone", filepath.Join(elsewhere, "foo=1"), "", targeted, "", false, false},
		{"a definition's #TARGET: leaves the path alone", filepath.Join(elsewhere, "foo=1"), "", targetedDef, "", false, false},
		{"a space cannot name an overlay", filepath.Join(elsewhere, "out data"), "", "", "", false, true},
		{"a name allows a space in the path", filepath.Join(elsewhere, "out data"), "star/2.7", "", "", false, false},
		{"images dir needs the encoded name", filepath.Join(images, "other"), "star/2.7", "", "", false, true},
		{"images dir with the encoded name", filepath.Join(images, "star--2.7"), "star/2.7", "", "", false, false},
		{"images dir needs the #TARGET: name", filepath.Join(images, "other"), "", targeted, "", false, true},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			got, note, err := resolvePrefix(tc.prefix, tc.own, tc.file)
			if (err != nil) != tc.err {
				t.Fatalf("err = %v, want error %v", err, tc.err)
			}
			want := tc.want
			if want == "" {
				want = tc.prefix
			}
			if got != want {
				t.Errorf("prefix = %q, want %q", got, want)
			}
			if (note != "") != tc.note {
				t.Errorf("note = %q, want a note: %v", note, tc.note)
			}
		})
	}
}

// A bare or partial name takes what is installed, and --latest takes the newest.
// A template named as its target resolves to a version; any other template key stays as typed, for the variant prompt.
func TestSolveCreateTakesAnInstalledVersionUnlessLatest(t *testing.T) {
	root := t.TempDir()
	for rel, body := range map[string]string{
		"tool/1.0":        "#DESC:test\n",
		"tool/1.2":        "#DESC:test\n",
		"other/2.0":       "#DESC:test\n",
		"vendor":          "#DESC:test\n#TARGET:vendor/{{version}}\n#PH: version values=1.0,2.0\n",
		"vendor-template": "#DESC:test\n#TARGET:vendor/{{version}}\n#PH: version values=1.0,2.0\n",
	} {
		path := filepath.Join(root, "recipes", filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(testenv.Recipe(rel, body)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	images := t.TempDir()
	if err := os.WriteFile(filepath.Join(images, "tool--1.0.sqf"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	oldSources, oldPaths := config.Global.Sources, config.GlobalDataPaths
	config.Global.Sources = []catalog.Spec{{Name: "test", Base: root}}
	config.GlobalDataPaths.ImagesDirs = []string{images}
	settingstest.Override(t, "default_distro", "ubuntu24")
	settingstest.OverrideList(t, "channels")
	config.ResetCatalog()
	build.InvalidateInstalledOverlays()
	t.Cleanup(func() {
		config.Global.Sources, config.GlobalDataPaths = oldSources, oldPaths
		config.ResetCatalog()
		build.InvalidateInstalledOverlays()
	})

	for _, tc := range []struct {
		input   string
		latest  bool
		want    string
		newer   string
		changed bool
	}{
		{"tool", false, "tool/1.0", "1.2", true},
		{"tool/1", false, "tool/1.0", "1.2", true},
		{"tool", true, "tool/1.2", "", true},
		{"tool/1.0", false, "tool/1.0", "", false},
		{"tool/1.0", true, "tool/1.0", "", false},
		{"other", false, "other/2.0", "", true},
		{"vendor", false, "vendor/2.0", "", true},
		{"vendor-template", false, "vendor-template", "", false},
	} {
		got, err := solveCreate(context.Background(), tc.input, tc.latest)
		if err != nil {
			t.Errorf("solveCreate(%q, latest=%v): %v", tc.input, tc.latest, err)
			continue
		}
		if got.Name != tc.want || got.Newer != tc.newer || got.Expanded != tc.changed {
			t.Errorf("solveCreate(%q, latest=%v) = %+v, want name %q newer %q expanded %v",
				tc.input, tc.latest, got, tc.want, tc.newer, tc.changed)
		}
	}
}

// A submitted build carries --usage when it was typed or record_usage names create.
func TestSubmittedBuildCarriesTheUsageFlag(t *testing.T) {
	t.Cleanup(func() { createUsage = false })
	if got := strings.Join(createJobFlags(), " "); strings.Contains(got, "--usage") {
		t.Errorf("nothing asked for = %q", got)
	}
	settingstest.OverrideList(t, "record_usage", "create")
	if got := strings.Join(createJobFlags(), " "); !strings.Contains(got, "--usage") {
		t.Errorf("record_usage names create = %q", got)
	}
	settingstest.OverrideList(t, "record_usage", "run")
	createUsage = true
	if got := strings.Join(createJobFlags(), " "); !strings.Contains(got, "--usage") {
		t.Errorf("a typed flag = %q", got)
	}
}

// With --yes, each axis takes the default offered: a tool's version the newest listed when none is installed, any other axis its default=. An axis without one is refused, naming it.
func TestResolveTemplateWithYesTakesTheDefaults(t *testing.T) {
	old := utils.YesMode
	utils.YesMode = true
	t.Cleanup(func() { utils.YesMode = old })

	entry := &recipe.Entry{
		Name:           "grch38/star-gencode",
		TargetTemplate: "grch38/star/{{star_version}}/gencode-{{read_length}}",
		PH:             map[string][]string{"star_version": {"2.7.11b", "2.7.11a"}, "read_length": {"100", "150"}},
		Deps:           []string{"star/{{star_version}}"},
		PHDefault:      map[string]string{"read_length": "150"},
	}
	got, err := resolveTemplateInteractively(t.Context(), entry)
	if err != nil || got != "grch38/star/2.7.11b/gencode-150" {
		t.Fatalf("got %q, %v; want the newest STAR listed and read_length's default=", got, err)
	}

	delete(entry.PHDefault, "read_length")
	_, err = resolveTemplateInteractively(t.Context(), entry)
	if err == nil || !strings.Contains(err.Error(), "read_length has no default") || !strings.Contains(err.Error(), "100, 150") {
		t.Fatalf("err = %v, want read_length refused with its values", err)
	}
}

// A name only a recipe for a newer client answers is refused as typed, and is not completed from conda first.
func TestSolveCreateRefusesANameForANewerClient(t *testing.T) {
	old := lifecycle.Client
	lifecycle.Client = "1.0.0"
	t.Cleanup(func() { lifecycle.Client = old })

	root := t.TempDir()
	path := filepath.Join(root, "recipes", "bcftools-template")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "#MIN_VERSION: 99.0\n#TARGET: bcftools/{{version}}\n#PH: version:1.20\n"
	if err := os.WriteFile(path, []byte(testenv.Recipe("bcftools-template", body)), 0o644); err != nil {
		t.Fatal(err)
	}
	oldSources := config.Global.Sources
	config.Global.Sources = []catalog.Spec{{Name: "test", Base: root}}
	settingstest.OverrideList(t, "channels")
	config.ResetCatalog()
	t.Cleanup(func() {
		config.Global.Sources = oldSources
		config.ResetCatalog()
	})

	_, err := solveCreate(t.Context(), "bcftools", false)
	if err == nil || err.Error() != "bcftools needs CondaTainer 99.0 or newer; this is 1.0.0" {
		t.Errorf("solveCreate = %v", err)
	}
	if solved, err := solveCreate(t.Context(), "bioconda::bcftools/1.20", false); err != nil || solved.Name != "bioconda::bcftools/1.20" {
		t.Errorf("solveCreate(channel) = %+v, %v", solved, err)
	}
}

func TestCheckFileFlags(t *testing.T) {
	oldFile, oldFrom := createFile, createFrom
	t.Cleanup(func() { createFile, createFrom = oldFile, oldFrom })
	for _, tc := range []struct {
		file, from string
		args       []string
		want       string
	}{
		{"env.yml", "", nil, ""},
		{"", "docker://ubuntu:24.04", nil, ""},
		{"", "", []string{"zlib"}, ""},
		{"env.yml", "", []string{"zlib", "xz"}, "--file takes no packages: zlib xz"},
		{"build.sh", "app.tar.gz", nil, "--file cannot be used with --from"},
	} {
		createFile, createFrom = tc.file, tc.from
		got := ""
		if err := checkFileFlags(tc.args); err != nil {
			got = err.Error()
		}
		if got != tc.want {
			t.Errorf("%+v: %q, want %q", tc, got, tc.want)
		}
	}
}

// A build gets the folder its --prefix names, and one that fails leaves no new folder behind.
func TestInPrefixFolder(t *testing.T) {
	prev := createPrefix
	t.Cleanup(func() { createPrefix = prev })
	dir := t.TempDir()
	createPrefix = filepath.Join(dir, "new", "sub", "tool")

	failed := errors.New("failed")
	err := inPrefixFolder(func() error {
		if !utils.DirExists(filepath.Dir(createPrefix)) {
			t.Error("the build started without its folder")
		}
		return failed
	})
	if !errors.Is(err, failed) || utils.DirExists(filepath.Join(dir, "new")) {
		t.Errorf("failed build: err = %v, folder left = %v", err, utils.DirExists(filepath.Join(dir, "new")))
	}
	if err := inPrefixFolder(func() error { return nil }); err != nil || !utils.DirExists(filepath.Dir(createPrefix)) {
		t.Errorf("good build: err = %v, want its folder kept", err)
	}
}

// A create that is not given --input - leaves its standard input to the caller, such as a loop over a list of names.
func TestInputOverridesLeaveStandardInputAlone(t *testing.T) {
	list := filepath.Join(t.TempDir(), "list")
	if err := os.WriteFile(list, []byte("bzip2=1.0.8\nxz=5.8.1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(list)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	old := os.Stdin
	os.Stdin = f
	t.Cleanup(func() { os.Stdin = old })

	got, err := inputOverrides(context.Background(), []string{"human=" + list})
	if err != nil || len(got) != 1 {
		t.Fatalf("inputOverrides = %v, %v; want the one override", got, err)
	}
	if left, _ := io.ReadAll(f); string(left) != "bzip2=1.0.8\nxz=5.8.1\n" {
		t.Errorf("standard input has %q left, want every line", left)
	}
}

// A build goes over the nearest installed copy. An update cannot when that directory is read-only, and a store build never does.
func TestCreateDirFor(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write to a read-only directory")
	}
	t.Cleanup(func() { createUpdate, createStore = false, false })
	writable, readOnly := t.TempDir(), t.TempDir()
	if err := os.Chmod(readOnly, 0o555); err != nil {
		t.Fatal(err)
	}
	copies := map[string]string{
		"mine/1":   filepath.Join(writable, "mine--1.sqf"),
		"shared/1": filepath.Join(readOnly, "shared--1.sqf"),
	}
	for _, tc := range []struct {
		name          string
		update, store bool
		want          string
	}{
		{"new/1", false, false, "/default"},
		{"mine/1", false, false, writable},
		{"shared/1", false, false, readOnly},
		{"mine/1", true, false, writable},
		{"shared/1", true, false, "/default"},
		{"mine/1", false, true, "/default"},
	} {
		createUpdate, createStore = tc.update, tc.store
		if got := createDirFor(tc.name, copies, "/default"); got != tc.want {
			t.Errorf("createDirFor(%s, update=%v, store=%v) = %s, want %s", tc.name, tc.update, tc.store, got, tc.want)
		}
	}
}

func TestCheckCondaInputs(t *testing.T) {
	t.Cleanup(func() { createInputs, createName, createPrefix, createFile, createFrom = nil, "", "", "", "" })
	for _, tc := range []struct {
		name, prefix, file string
		refused            bool
	}{
		{"", "", "", false},
		{"x", "", "", true},
		{"", "./x", "", true},
		{"x", "", "env.yml", true},
		{"", "", "env.yml", true},
		{"x", "", "build.sh", false},
		{"", "./x", "tool.def", false},
	} {
		createInputs, createName, createPrefix, createFile = []string{"a=b"}, tc.name, tc.prefix, tc.file
		if err := checkCondaInputs(); (err != nil) != tc.refused {
			t.Errorf("%+v: err = %v", tc, err)
		}
	}
}

func TestOneOverlayIsNotBuiltFromTwoChannels(t *testing.T) {
	for _, tc := range []struct {
		packages []string
		refused  bool
	}{
		{[]string{"tool/1.0", "tool/1.0"}, false},
		{[]string{"bioconda::tool/1.0", "bioconda::tool/1.0"}, false},
		{[]string{"bioconda::tool/1.0", "tool/2.0"}, false},
		{[]string{"bioconda::tool/1.0", "tool/1.0"}, true},
		{[]string{"bioconda::tool/1.0", "conda-forge::tool/1.0"}, true},
	} {
		given := map[string]string{}
		var err error
		for _, pkg := range tc.packages {
			name := pkg
			if _, rest, ok := strings.Cut(pkg, "::"); ok {
				name = rest
			}
			err = errors.Join(err, checkOneChannel(given, name, pkg))
		}
		if (err != nil) != tc.refused {
			t.Errorf("%v: err = %v, want refused = %v", tc.packages, err, tc.refused)
		}
	}
}
