package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/chzyer/readline"
	"github.com/condatainer/condatainer/internal/build"
	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/catalog"
	"github.com/condatainer/condatainer/internal/conda"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/image/tool"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/runtime/apptainer"
	"github.com/condatainer/condatainer/internal/runtime/usage"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/settings"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// Variables to hold flag values
var (
	createName       string
	createPrefix     string
	createFile       string
	createFrom       string
	createBin        []string
	createSources    []string
	createUpdate     bool
	createStore      bool
	createNoPrebuilt bool
	createInputs     []string
	createLayer      string
	createDryRun     bool
	createUsage      bool
	createDesc       string
	createJSON       bool
	createNeededBy   bool
	createLatest     bool
	createWait       bool

	// createFlagSet is createCmd.Flags(), held here so createJobFlags does not refer to createCmd.
	createFlagSet *pflag.FlagSet

	// compFlagNames is the set of compression flags, generated from build.CompressOptions.
	compFlagNames map[string]bool

	// targetFlagNames is the set of flags shown under "Target Flags:" in help: what to create, from where, and where it lands.
	targetFlagNames = map[string]bool{
		"name": true, "prefix": true, "file": true, "from": true, "bin": true,
		"layer": true, "desc": true, "source": true, "channel": true,
	}

	// buildFlagNames is the set of flags shown under "Build Flags:" in help.
	buildFlagNames = map[string]bool{
		"block-size":      true,
		"data-block-size": true, "always-submit": true, "no-submit": true, "store": true, "no-prebuilt": true,
		"input": true,
		"wait":  true,
	}
)

// jobRepeats marks a flag in a job rule table that the job's command repeats. Any other text is the reason it does not.
const jobRepeats = "repeated"

// createJobRules says, for every create flag, whether a submitted build repeats it.
//   - A new create flag must be listed here, and TestEveryCreateFlagHasAJobRule fails until it is.
//   - A repeated flag also goes into createJobFlags. The compression flags are repeated through compFlagNames.
var createJobRules = map[string]string{
	"source": jobRepeats, "layer": jobRepeats, "channel": jobRepeats,
	"block-size": jobRepeats, "data-block-size": jobRepeats,
	"desc": "the build it describes repeats it",
	"name": "the job builds by target", "prefix": "the job builds by target",
	"file": "the job builds by target", "from": "an image or an archive is never built in a job",
	"bin":    "an archive is never built in a job",
	"update": "the command builder adds it", "store": "the command builder adds it",
	"no-prebuilt":   "the command builder adds it",
	"input":         "the job reads it on standard input",
	"no-submit":     "the job is the submission",
	"dry-run":       "a dry run submits no job",
	"json":          "output format of this run",
	"always-submit": "decides whether to submit, not what is built",
	"needed-by":     "the job builds by target",
	"latest":        "the job builds by target",
	"no-project":    "the job builds by target",
	"usage":         jobRepeats,
	"wait":          jobRepeats,
}

// withInputOverrides puts the sources named for inputs into ctx: --input, and the lines --input - reads.
func withInputOverrides(ctx context.Context) (context.Context, error) {
	overrides, err := inputOverrides(ctx, createInputs)
	if err != nil {
		return ctx, err
	}
	return build.WithInputOverrides(ctx, overrides), nil
}

// inputOverrides reads the --input values. Only the value - reads lines on standard input, which is how a submitted job gets its overrides.
func inputOverrides(ctx context.Context, values []string) ([]build.InputOverride, error) {
	named := slices.DeleteFunc(slices.Clone(values), func(v string) bool { return v == build.StdinInput })
	overrides, err := build.ParseInputOverrides(named)
	if err != nil || len(named) == len(values) {
		return overrides, err
	}
	piped, err := build.ReadOverrideLines(ctx)
	if err != nil {
		return nil, err
	}
	return append(overrides, piped...), nil
}

// createJobFlags are the flags a submitted build has to repeat: the node re-runs
// create from the name alone, so anything that changes what is built or where it
// lands has to travel with it. Submission and mode flags are left out — the job
// is the submission, and it builds by name.
func createJobFlags() []string { return createJobFlagsFor(createLayer) }

// createJobFlagsFor is createJobFlags for a build placed in layer, or "" for one a prefix places.
func createJobFlagsFor(layer string) []string {
	var flags []string
	for _, source := range createSources {
		flags = append(flags, "--source", source)
	}
	if layer != "" {
		flags = append(flags, "--layer", layer)
	}
	flags = append(flags, usage.JobFlags(usage.KindCreate, createUsage)...)
	if createWait {
		flags = append(flags, "--wait")
	}
	return append(flags, settings.ChangedFlags(createFlagSet,
		"channels", "build.block_size", "build.data_block_size", "build.compress_args")...)
}

var createCmd = &cobra.Command{
	// The second usage line is indented as cobra indents the first.
	Use:     "create [flags] [packages...]\n  condatainer create --needed-by [flags] <scripts or directories...>",
	Aliases: []string{"install", "i"},
	Short:   "Build or pull read-only overlays",
	Long: `Build read-only .sqf overlays, or pull prebuilt ones.

What to build from:
  samtools/1.22     A recipe, or else a Conda package
  -n NAME pkg pkg   Several Conda packages in one overlay
  -f FILE           A Conda file, a script, a definition or a .sif image
  --from SOURCE     An image such as docker://ubuntu:24.04, or a downloaded app
  --needed-by FILE  Everything your scripts declare

Where the overlay goes:
- Each package becomes an overlay with its name. -l chooses the layer.
- -n sets the name. -p writes a file instead, such as ./env.sqf.
- -f without -n or -p writes the overlay next to the file.

When it is already installed:
- An overlay installed in any layer is skipped. With -l, only that layer counts.
- -u builds an installed overlay again, over the copy found first.

create exits 3 when it submitted build jobs to the scheduler.
For the scripts of a project, use project restore, not --needed-by.`,
	Example: `  condatainer create samtools/1.22
  condatainer create samtools --latest          # The newest, not an installed
  condatainer create --source lab star/2.7.11b  # Only from the source lab
  condatainer create -n nvim nvim nodejs        # Several packages, one overlay
  condatainer create -p ./plot matplotlib pandas
  condatainer create -f environment.yml -p ./myenv

  # An app you download, and an input a recipe asks for
  condatainer create -n app/1.2 --from app-1.2-linux-x64.tar.gz
  condatainer create --input crx=cellranger-9.0.1.tar.gz cellranger/9.0.1

  condatainer create --needed-by run.sh         # Install what a script declares
  condatainer create --needed-by src/ -y        # Subfolders too, no question`,
	SilenceUsage: true,
	PreRunE: func(cmd *cobra.Command, args []string) error {
		return config.SelectSources(createSources)
	},
	Run: func(cmd *cobra.Command, args []string) {
		ctx := cmd.Context()
		// 1. Validation Logic
		if createNeededBy {
			if err := checkNeededByFlags(args); err != nil {
				ExitWithError("%v", err)
			}
		}
		if createLatest && (createName != "" || createPrefix != "" || createFile != "" || createFrom != "") {
			ExitWithError("--latest takes package names, not --name, --prefix, --file or --from")
		}
		if len(args) == 0 && createFile == "" && createFrom == "" {
			ExitWithError("give a package, --file, --from or --needed-by")
		}
		if createFrom != "" && createName == "" && createPrefix == "" {
			ExitWithError("--from needs --name or --prefix")
		}
		if err := checkFileFlags(args); err != nil {
			ExitWithError("%v", err)
		}
		if err := checkFromFlags(args); err != nil {
			ExitWithError("%v", err)
		}
		if err := checkCondaInputs(); err != nil {
			ExitWithError("%v", err)
		}
		if createFile != "" && !utils.IsSandboxDir(createFile) {
			if err := utils.CheckFile(createFile); err != nil {
				ExitWithError("--file: %s %v", createFile, err)
			}
		}
		if createJSON && !createDryRun {
			ExitWithError("create prints JSON only with --dry-run")
		}
		if createName != "" {
			if err := module.CheckName(normalizedTargetName(), false); err != nil {
				ExitWithError("--name %q: %v", createName, err)
			}
		}
		createDesc = strings.TrimSpace(createDesc)
		if strings.ContainsAny(createDesc, "\r\n") {
			ExitWithError("--desc must be one line")
		}
		// A dry run plans without asking a recipe's questions.
		if createDryRun {
			ctx = build.PlanOnly(ctx)
		}
		if createWait {
			ctx = build.WithLockWait(ctx)
		}
		ctx, err := withInputOverrides(ctx)
		if err != nil {
			ExitWithError("%v", err)
		}
		if err := checkPrefix(createPrefix); err != nil {
			ExitWithError("%v", err)
		}
		if derived := derivePrefixFromFile(createFile, createPrefix, createName); derived != "" {
			createPrefix = derived
		}
		if createPrefix != "" {
			resolved, note, err := resolvePrefix(createPrefix, createName, createFile)
			if err != nil {
				ExitWithError("%v", err)
			}
			createPrefix = resolved
			if note != "" {
				utils.PrintNote("%s", note)
			}
			if err := checkPrefixFile(createPrefix + ".sqf"); err != nil {
				ExitWithError("%v", err)
			}
		}
		// Checked after the derivation above, which turns a bare `-f env.yml` into
		// a prefix: it is the prefix that conflicts, however it arrived. A prefix
		// names an exact output path, while the store generates its filename from
		// the artifact's keys — the filename there is the address. Everything else
		// builds into an images directory and can be filed by identity.
		if createPrefix != "" {
			if createStore {
				ExitWithError("--store takes --name, not --prefix")
			}
			if createLayer != "" {
				ExitWithError("--layer cannot be used with --prefix, which already says where the overlay goes")
			}
		}
		if createDesc != "" && createName == "" && createPrefix == "" && len(args) > 1 {
			ExitWithError("--desc describes one overlay: give one package, --name or --prefix")
		}

		// 2. Apptainer runs every build, and what a build makes is mounted to use,
		// so fail here rather than after resolution has already fetched recipes.
		// The base image is not checked: it is an implicit prerequisite of the
		// plan, built with everything else.
		if _, err := apptainer.Resolve(apptainer.Need{Overlays: true}); err != nil {
			ExitWithError("cannot build an overlay: %v", err)
		}

		usage.Configure(usage.KindCreate, createUsage)
		if createNeededBy {
			runCreateNeededBy(ctx, args)
			return
		}

		// 6. Normalize package names (only for build-script mode, not for conda/prefix/source modes)
		normalizedArgs := args
		if createName == "" && createPrefix == "" && createFrom == "" {
			normalizedArgs = make([]string, len(args))
			for i, arg := range args {
				if err := checkPackageArg(arg); err != nil {
					ExitWithError("%v", err)
				}
				solved, err := solveCreate(cmd.Context(), arg, createLatest)
				if condaMiss(err) {
					ExitWithError("%s: %v", arg, err)
				}
				if err != nil {
					ExitWithError("%v", err)
				}
				typedName(solved.Name, module.Normalize(arg))
				if solved.Newer != "" {
					createNewer[solved.Name] = solved.Newer
				}
				normalizedArgs[i] = solved.Name
			}
		}

		// 7b. Handle --no-prebuilt
		if createNoPrebuilt {
			config.Global.SkipPrebuilt = true
		}

		// 8. Announce update mode
		if createUpdate {
			utils.PrintNote("Update mode: existing overlays will be rebuilt.")
		}

		// 9. Execute create based on mode
		if createFrom != "" {
			// Mode: --from (external image like docker://ubuntu)
			runCreateFromSource(ctx)
		} else if createPrefix != "" && len(args) > 0 {
			// Mode: --prefix + packages (conda env at custom path, like conda create -p)
			runCreateWithPrefixAndPackages(ctx, args)
		} else if createPrefix != "" {
			// Mode: --prefix (with --file for YAML/def/sh)
			runCreateWithPrefix(ctx)
		} else if createName != "" {
			// Mode: --name (multiple packages or YAML into one sqf)
			// Pass original args for conda package names (not normalized)
			runCreateWithName(ctx, args)
		} else {
			// Mode: Default (each package gets its own sqf via BuildObject)
			runCreatePackages(ctx, normalizedArgs)
		}
	},
}

func init() {
	rootCmd.AddCommand(createCmd)

	// Register Flags
	f := createCmd.Flags()
	createFlagSet = f
	f.StringVarP(&createName, "name", "n", "", "Name of the overlay, such as app/1.2 (with --prefix: the name recorded in it)")
	f.StringVarP(&createPrefix, "prefix", "p", "", "Write the overlay to this file, with or without .sqf")
	f.StringVarP(&createFile, "file", "f", "", "Build from this file: .yml or .txt (Conda), .sh, .def, .sif, or a sandbox directory")
	f.StringVar(&createDesc, "desc", "", "Description of the overlay (Conda package, --name or --prefix)")
	f.StringVar(&createFrom, "from", "", "Build from an image URI, or an archive or program (a link or a file)")
	f.StringSliceVar(&createBin, "bin", nil, "With --from archive, programs to put on PATH, e.g. app,'tool*' (default all)")
	settings.AddFlag(f, "build.block_size", "block-size", settings.Usage("SquashFS block size of all overlays except data (4k to 1m, e.g. 256k)"))
	settings.AddFlag(f, "build.data_block_size", "data-block-size", settings.Usage("SquashFS block size of data overlays (4k to 1m, e.g. 512k)"))
	settings.AddFlag(f, "channels", "channel", settings.Short("c"), settings.Usage("Conda channel to use (overrides config; repeatable)"))
	f.StringArrayVarP(&createSources, "source", "s", nil,
		"Use only this configured source, in flag order (repeatable)")
	f.BoolVarP(&createUpdate, "update", "u", false, "Build overlays again, even if they are installed")
	f.BoolVar(&createWait, "wait", false, "Wait while another run builds the same overlay")
	f.BoolVar(&createStore, "store", false, "Build into the store, filed under its identity")
	f.StringArrayVar(&createInputs, "input", nil, "Give a recipe its input as NAME=VALUE, a link or a file (repeatable)")
	f.BoolVar(&createNoPrebuilt, "no-prebuilt", false, "Build from the recipe instead of pulling a prebuilt overlay")
	layerFlag(createCmd, &createLayer, "Build into this layer", "")
	f.BoolVar(&createUsage, usage.Flag, false, "Print the wall time, CPU time and peak memory the build used")
	f.BoolVar(&createDryRun, "dry-run", false, "Show what would be built, pulled or submitted, without doing it")
	f.BoolVar(&createNeededBy, "needed-by", false, "Take scripts and directories, and install what they declare")
	f.BoolVar(&createLatest, "latest", false, "Take the newest version, not an installed one")
	f.BoolVar(&noProjectRequested, "no-project", false, "Ignore the project: its lock, root and distro")
	jsonFlag(f, &createJSON)
	settings.AddFlag(f, "build.always_submit", "always-submit", settings.Usage("Always submit this kind of build as a job: data, app, os or all"))
	settings.AddSwitch(f, "scheduler.submit_job", "no-submit", "false", settings.Usage("Disable job submission (build locally)"))

	for _, opt := range build.CompressOptions {
		settings.AddSwitch(f, "build.compress_args", opt.Name, opt.Name, settings.Usage(opt.Description))
	}
	registerSettingFlagCompletions(createCmd)
	createCmd.RegisterFlagCompletionFunc("file", completeFiles(slices.Concat(condaFileExts, recipeFileExts))) //nolint:errcheck
	createCmd.RegisterFlagCompletionFunc("source", sourceHandleCompletion)                                    //nolint:errcheck

	// Mark compression flags in their own section
	compFlagNames = make(map[string]bool, len(build.CompressOptions))
	for _, opt := range build.CompressOptions {
		compFlagNames[opt.Name] = true
	}

	// Custom usage: two labeled sections — "Flags:" and "Build Flags:"
	createCmd.SetUsageFunc(func(cmd *cobra.Command) error {
		fmt.Fprintf(cmd.OutOrStderr(), "Usage:\n  %s\n", cmd.UseLine())
		if len(cmd.Aliases) > 0 {
			fmt.Fprintf(cmd.OutOrStderr(), "\nAliases:\n  %s\n", cmd.NameAndAliases())
		}
		if cmd.HasExample() {
			fmt.Fprintf(cmd.OutOrStderr(), "\nExamples:\n%s\n", cmd.Example)
		}
		general := pflag.NewFlagSet("", pflag.ContinueOnError)
		target := pflag.NewFlagSet("", pflag.ContinueOnError)
		build := pflag.NewFlagSet("", pflag.ContinueOnError)
		compress := pflag.NewFlagSet("", pflag.ContinueOnError)
		cmd.LocalFlags().VisitAll(func(fl *pflag.Flag) {
			if compFlagNames[fl.Name] {
				compress.AddFlag(fl)
			} else if buildFlagNames[fl.Name] {
				build.AddFlag(fl)
			} else if targetFlagNames[fl.Name] {
				target.AddFlag(fl)
			} else {
				general.AddFlag(fl)
			}
		})
		if general.HasFlags() {
			fmt.Fprintf(cmd.OutOrStderr(), "\nFlags:\n%s", flagUsages(general))
		}
		if target.HasFlags() {
			fmt.Fprintf(cmd.OutOrStderr(), "\nTarget Flags:\n%s", flagUsages(target))
		}
		if build.HasFlags() {
			fmt.Fprintf(cmd.OutOrStderr(), "\nBuild Flags:\n%s", flagUsages(build))
		}
		if compress.HasFlags() {
			fmt.Fprintf(cmd.OutOrStderr(), "\nCompression Flags (default: build.compress_args):\n%s", flagUsages(compress))
		}
		if cmd.HasAvailableInheritedFlags() {
			fmt.Fprintf(cmd.OutOrStderr(), "\nGlobal Flags:\n%s", wrappedFlagUsages(cmd.InheritedFlags()))
		}
		return nil
	})
}

// writableImagesDirFor resolves where a build installs: the layer named, or the
// furthest-out writable directory when none is.
//
// A layer is the only placement control offered, and it is local — LayerUser is
// $SCRATCH on one machine and the XDG data dir on another — so it is a choice
// made per invocation and never recorded anywhere.
func writableImagesDirFor(layer string) (string, error) {
	if strings.TrimSpace(layer) == "" {
		dir, err := config.GetWritableImagesDir()
		if err != nil {
			return "", fmt.Errorf("no writable images directory found: %w", err)
		}
		return dir, nil
	}
	selected, err := config.ParseDataLayer(layer)
	if err != nil {
		return "", err
	}
	return config.GetWritableImagesDirIn(selected)
}

// getWritableImagesDir returns the writable images directory or exits with an error.
// The plan names it with its data layer, since which directories are writable decides
// whether an overlay is installed for everyone or only for the user.
func getWritableImagesDir() string {
	dir, err := writableImagesDirFor(createLayer)
	if err != nil {
		ExitWithError("%v", err)
	}
	createPlanDir = dir
	return dir
}

// createCopies are the installed overlays that count for this create, by name: those of --layer, else of every layer, the nearest copy of each.
func createCopies() (map[string]string, error) {
	var dirs []string
	if createLayer != "" {
		var err error
		if dirs, err = imageDirsOfLayer(createLayer); err != nil {
			return nil, err
		}
	}
	// Exact names only: an alias would make a bare name look installed when only <base>/<name> is.
	scan, _ := image.ScanOverlays(image.ScanOptions{Dirs: dirs})
	return image.FirstPaths(scan), nil
}

// createDirFor is the images directory a build of name goes to: the one its installed copy is in, else fallback.
//   - An update builds over the copy, unless its directory is not writable.
//   - --store files a build beside any copy, so it takes fallback.
func createDirFor(name string, copies map[string]string, fallback string) string {
	path := copies[name]
	if path == "" || createStore {
		return fallback
	}
	dir := filepath.Dir(path)
	if createUpdate && !utils.CanWriteToDir(dir) {
		return fallback
	}
	return dir
}

// namedImagesDir is the images directory the overlay called name goes to, and the installed copies it was chosen from. It exits on failure.
func namedImagesDir(name string) (string, map[string]string) {
	fallback := getWritableImagesDir()
	copies, err := createCopies()
	if err != nil {
		ExitWithError("%v", err)
	}
	return createDirFor(name, copies, fallback), copies
}

// readLineWithCompletion reads a line from stdin with tab-completion over completions.
// Ctrl-C / EOF and context cancellation all return context.Canceled.
func readLineWithCompletion(ctx context.Context, prompt string, completions []string) (string, error) {
	items := make([]readline.PrefixCompleterInterface, len(completions))
	for i, v := range completions {
		items[i] = readline.PcItem(v)
	}
	rl, err := readline.NewEx(&readline.Config{
		Prompt:       prompt,
		AutoComplete: readline.NewPrefixCompleter(items...),
	})
	if err != nil {
		return "", err
	}
	defer rl.Close()

	type result struct {
		s   string
		err error
	}
	ch := make(chan result, 1)
	go func() {
		s, err := rl.Readline()
		ch <- result{strings.TrimSpace(s), err}
	}()

	select {
	case <-ctx.Done():
		rl.Close()
		return "", context.Canceled
	case r := <-ch:
		if r.err == readline.ErrInterrupt || r.err == io.EOF {
			return "", context.Canceled
		}
		return r.s, r.err
	}
}

// resolveTemplateInteractively prompts for each placeholder of a template and returns the concrete name its #TARGET: makes.
//   - The default offered is catalog.AxisDefaults: a tool's version offers the newest installed, else default=, else the newest listed. Any other axis offers default=, and without one must be answered.
//   - With --yes, each default is taken without asking, and an axis without one is refused.
func resolveTemplateInteractively(ctx context.Context, info *recipe.Entry) (string, error) {
	utils.PrintMessage("Placeholder template: %s", info.Name)
	if info.Description != "" {
		utils.PrintMessage("%s", info.Description)
	}
	if info.TargetTemplate != "" {
		fmt.Fprintf(os.Stdout, "Target: %s\n", info.TargetTemplate)
	}
	tmpl := recipe.NewTemplate(info.TargetTemplate)
	names := tmpl.Names()
	chosenVars := make(map[string]string, len(names))
	copies, err := createCopies()
	if err != nil {
		return "", err
	}
	defaults := catalog.AxisDefaults(info, build.VersionsOf(copies))

	for _, key := range names {
		vals, ok := info.PH[key]
		if !ok {
			continue
		}

		// Separate concrete values from "*"
		var concrete []string
		hasOpen := false
		for _, v := range vals {
			if v == "*" {
				hasOpen = true
			} else {
				concrete = append(concrete, v)
			}
		}
		defaultVal := defaults[key]

		// Whole numbers in a row are a range. A list still long shows its two ends, in the order written.
		folded := notation.FoldRanges(concrete)
		shown := strings.Join(folded, ", ")
		if len(folded) > 8 {
			shown = shortList(concrete)
		}
		var prompt string
		switch {
		case hasOpen && len(concrete) > 0:
			prompt = fmt.Sprintf("  %s [suggested: %s, or any value]", key, shown)
		case hasOpen:
			prompt = fmt.Sprintf("  %s [any value]", key)
		default:
			prompt = fmt.Sprintf("  %s [%s]", key, shown)
		}
		if defaultVal != "" {
			prompt += fmt.Sprintf(" (default: %s)", defaultVal)
		}
		prompt += ": "

		if utils.ShouldAnswerYes() {
			if defaultVal == "" {
				return "", fmt.Errorf("%s has no default, so --yes cannot choose it; give the full name, with %s one of: %s", key, key, strings.Join(vals, ", "))
			}
			fmt.Printf("%s%s\n", prompt, defaultVal)
			chosenVars[key] = defaultVal
			continue
		}

		for {
			input, err := readLineWithCompletion(ctx, prompt, concrete)
			if err != nil {
				return "", err
			}

			// Empty input → use default
			if input == "" {
				if defaultVal == "" {
					utils.PrintWarning("No default available for %q — please enter a value.", key)
					continue
				}
				chosenVars[key] = defaultVal
				break
			}

			// For closed lists, validate against known values
			if !hasOpen {
				valid := false
				for _, v := range concrete {
					if v == input {
						valid = true
						break
					}
				}
				if !valid {
					utils.PrintWarning("Invalid value %q for %s. Valid values: %s",
						input, key, strings.Join(concrete, ", "))
					continue
				}
			}

			chosenVars[key] = input
			break
		}
	}

	concrete, err := tmpl.Fill(chosenVars)
	if err != nil {
		return "", err
	}
	fmt.Fprintf(os.Stdout, "  → Creating %s\n", concrete)
	return concrete, nil
}

// createSolved is what a create argument means.
type createSolved struct {
	// Name is the concrete module.
	Name string
	// Expanded is true when Name is not what was typed.
	Expanded bool
	// Newer is a version newer than the installed one that the sources offer for a bare or partial name.
	Newer string
}

// solveCreate resolves a create argument to one concrete module: catalog.SolveName, then anaconda.org's package index, so "r", "rstudio-server" and a bare or partial Conda name like "openjdk/17" each land on one version.
//   - A bare or partial name resolves to the newest installed version it admits, and to the newest anywhere only when none is installed. With --layer only that layer's count, and latest skips the installed ones.
//   - A name that landed on an installed version carries the newer version the sources offer, if there is one. Conda is not asked.
//   - A template's index key that is not a module name is returned as the key, for the variant prompt that follows.
//   - A channel-annotated name, and a name with a slash before its version that no source answers, are returned unchanged.
//   - A Conda name no channel lists is an error that names no package, so the caller adds the name as typed.
//   - A name that only an unusable recipe answers is refused. A newer recipe passed over for needing a newer client is noted.
func solveCreate(ctx context.Context, nameVersion string, latest bool) (createSolved, error) {
	normalized := module.Normalize(nameVersion)
	if normalized == "" || strings.Contains(normalized, "::") {
		return createSolved{Name: normalized}, nil
	}
	cat, err := config.OpenCatalog(ctx)
	if err != nil {
		return createSolved{Name: normalized}, nil
	}
	var have module.Have
	if !latest {
		copies, err := createCopies()
		if err != nil {
			return createSolved{Name: normalized}, err
		}
		have = build.VersionsOf(copies)
	}
	distro := projectDefaultDistro()
	res, found, err := cat.SolveNameOrFamily(ctx, have, distro, normalized)
	if errors.Is(err, catalog.ErrSkippedRecipe) {
		return createSolved{Name: normalized}, err
	}
	if err == nil && found {
		solved := createSolved{Name: res.Name, Expanded: res.Name != normalized}
		if res.Installed != "" && solved.Expanded {
			solved.Newer = newerVersion(ctx, cat, distro, normalized, res.Name)
		}
		if want, err := module.ParseDep(normalized); err == nil && res.Installed == "" {
			if name, release, ok := cat.Passed(ctx, distro, want, res.Name); ok {
				utils.PrintNote("Skipped %s: needs CNT %s", name, release)
			}
		}
		return solved, nil
	}

	resolved, err := solveCondaName(ctx, normalized)
	if err != nil {
		return createSolved{Name: normalized}, err
	}
	if resolved != "" {
		return createSolved{Name: resolved, Expanded: resolved != normalized}, nil
	}
	return createSolved{Name: normalized}, nil
}

// solveCreateName is solveCreate for the newest version, installed or not: it returns the module and whether it differs from what was typed.
func solveCreateName(ctx context.Context, nameVersion string) (string, bool, error) {
	solved, err := solveCreate(ctx, nameVersion, true)
	return solved.Name, solved.Expanded, err
}

// newerVersion is the version of what the sources offer for normalized when it is newer than installed, or "".
func newerVersion(ctx context.Context, cat catalog.Catalog, distro, normalized, installed string) string {
	res, found, err := cat.SolveName(ctx, nil, distro, normalized)
	if err != nil || !found || res.Name == installed {
		return ""
	}
	have, errHave := module.ParseDep(installed)
	want, errWant := module.ParseDep(res.Name)
	if errHave != nil || errWant != nil || have.Name != want.Name || utils.CompareVersions(want.Version, have.Version) <= 0 {
		return ""
	}
	return want.Version
}

// errCondaSearch reports that conda's channels could not be searched.
var errCondaSearch = errors.New("cannot search conda")

// condaMiss reports whether err is conda's answer for a name, which names no package.
func condaMiss(err error) bool {
	return errors.Is(err, conda.ErrNoRelease) || errors.Is(err, build.ErrNoPackage) || errors.Is(err, errCondaSearch)
}

// solveCondaName resolves name against the first configured channel that carries it, so a bare or partial name lands on an exact version before micromamba solves.
//   - A version no channel lists, a package no channel carries and a failed search are errors that name no package.
//   - A name with a slash before its version is no conda package, and is returned as "".
func solveCondaName(ctx context.Context, name string) (string, error) {
	dep, err := module.ParseDep(name)
	if err != nil || strings.Contains(dep.Name, "/") {
		return "", nil
	}
	versions, err := build.CondaVersions(ctx, dep.Name)
	if errors.Is(err, build.ErrNoPackage) {
		return "", err
	}
	if err != nil {
		return "", fmt.Errorf("%w: %w", errCondaSearch, err)
	}
	version, err := conda.Release(dep, versions)
	if err != nil {
		return "", err
	}
	return dep.Name + "/" + version, nil
}

// runCreatePackages creates separate sqf files for each package using BuildGraph, and exits when jobs were submitted.
// Example: condatainer create samtools/1.16 bcftools/1.15
func runCreatePackages(ctx context.Context, packages []string) {
	graph, built := buildPackages(ctx, packages)
	finishBuild(graph, built)
}

// buildPackages builds the packages as separate overlays. It returns the graph and how many overlays it builds, pulls or rebuilds, or nil for a dry run.
func buildPackages(ctx context.Context, packages []string) (*build.BuildGraph, int) {
	imagesDir := getWritableImagesDir()
	copies, err := createCopies()
	if err != nil {
		ExitWithError("%v", err)
	}

	buildObjects := make([]*build.BuildObject, 0, len(packages))
	given := map[string]string{}
	for _, pkg := range packages {
		// A bare template name does not identify an artifact; ask which member.
		if cat, err := config.OpenCatalog(ctx); err == nil {
			if m, found, err := cat.Lookup(ctx, pkg); err == nil && found &&
				m.Entry.IsTemplate && len(m.Vars) == 0 {
				if createJSON {
					ExitWithError("%s is a template; with --json, give the full name of one variant; `condatainer show %s` lists the values", pkg, pkg)
				}
				resolved, err := resolveTemplateInteractively(ctx, m.Entry)
				if err != nil {
					if errors.Is(err, context.Canceled) {
						ExitWithError("Template resolution cancelled for %s", pkg)
					}
					ExitWithError("Cannot choose a variant of %s: %v", pkg, err)
				}
				pkg = resolved
			}
		}
		if _, ok := createTyped[pkg]; !ok {
			typedName(pkg, pkg)
		}

		name := pkg
		if _, rest, ok := strings.Cut(pkg, "::"); ok {
			name = rest
		}
		if err := checkOneChannel(given, name, pkg); err != nil {
			ExitWithError("%v", err)
		}
		dir := createDirFor(name, copies, imagesDir)

		var bo *build.BuildObject
		var err error
		if createStore {
			bo, err = build.NewStoreBuildObject(ctx, pkg, dir, createUpdate)
		} else {
			bo, err = build.NewBuildObject(ctx, pkg, false, dir, createUpdate)
		}
		if err != nil {
			exitUnreadable(pkg, err)
		}
		if createDesc != "" {
			if bo.BuildType() != build.BuildTypeConda && !bo.IsInstalled() {
				ExitWithError("--desc does not take a recipe name (%s). It takes a Conda package, --name, --prefix or --file.", pkg)
			}
			bo.SetDescription(createDesc)
		}
		applyStoreOverflow(bo)
		if err := checkUpdate(bo.NameVersion(), bo.TargetOverlayPath()); err != nil {
			ExitWithError("%v", err)
		}
		utils.PrintDebug("[CREATE] BuildObject created:\n%s", bo)
		buildObjects = append(buildObjects, bo)
	}

	graph, err := build.NewBuildGraph(ctx, buildObjects, imagesDir, scheduler.Enabled(), createUpdate)
	if err != nil {
		ExitWithError("cannot plan the build: %v", err)
	}
	if err := graph.CheckInputOverrides(); err != nil {
		ExitWithError("%v", err)
	}
	graph.SetJobFlags(createJobFlags())
	steps := graph.Plan()
	if createDryRun {
		reportCreatePlan(steps)
		return nil, 0
	}
	if !planShown {
		showPlan(steps)
	}

	if err := graph.Run(ctx); err != nil {
		exitOnBuildError(err)
	}
	return graph, builtCount(steps)
}

// checkOneChannel refuses a second package that builds the overlay called name from another channel. given holds the package seen for each name.
func checkOneChannel(given map[string]string, name, pkg string) error {
	name = module.Normalize(name)
	first, ok := given[name]
	if !ok {
		given[name] = pkg
		return nil
	}
	channel := func(p string) string {
		c, _, ok := strings.Cut(p, "::")
		if !ok {
			return ""
		}
		return c
	}
	if channel(first) != channel(pkg) {
		return fmt.Errorf("%s and %s are the same overlay: give one of them", first, pkg)
	}
	return nil
}

// derivePrefixFromFile returns the prefix --file implies, or "" when the user
// already named a target. The mode dispatch tests --prefix before --name, so a
// prefix derived while --name is set would silently win over it.
func derivePrefixFromFile(file, prefix, name string) string {
	if file == "" || prefix != "" || name != "" {
		return ""
	}
	return file[:len(file)-len(filepath.Ext(file))]
}

// scriptTarget is the name a shell script or definition declares with #TARGET:,
// or "".
func scriptTarget(file string) string {
	if !isExternalBuildFile(file) {
		return ""
	}
	target, _ := build.ExternalTarget(file)
	return target
}

// resolvePrefix settles --prefix against what names the artifact: --name, else
// the script's or definition's #TARGET:, else the basename itself. The first two leave the
// prefix a plain path, except directly in an images directory, where the
// filename is the address and has to be the name's. The basename is spelled as
// the name it reads as (my--env and my=1 are name/version spellings), and
// note says so when that differs from what was typed.
// A trailing .sqf is dropped, since the build adds it: out/x.sqf and out/x name one file.
// One whose basename would name the overlay with a space is refused.
func resolvePrefix(prefix, name, file string) (resolved, note string, err error) {
	prefix = strings.TrimSuffix(prefix, ".sqf")
	if name == "" {
		name = scriptTarget(file)
	}
	if name != "" {
		return prefix, "", checkImageDirPrefix(prefix, module.Normalize(name))
	}
	base := filepath.Base(prefix)
	named := module.Normalize(base)
	if err := checkNameSpaces(named); err != nil {
		return prefix, "", err
	}
	if named == base {
		return prefix, "", nil
	}
	spelled := image.EncodeArtifactName(named)
	note = fmt.Sprintf("--prefix '%s' names the overlay '%s'", base, named)
	if spelled != base {
		note += fmt.Sprintf("; the file is %s.sqf", spelled)
	}
	return filepath.Join(filepath.Dir(prefix), spelled), note, nil
}

// checkNameSpaces refuses a file name that would give its overlay a name with a space.
func checkNameSpaces(name string) error {
	if strings.ContainsFunc(name, unicode.IsSpace) {
		return utils.Refuse(module.ErrInvalidName, "file name %q: an overlay name cannot hold a space", name)
	}
	return nil
}

// checkPackageArg refuses a package argument that cannot name an overlay. A version range is Conda's to read, so its refusal says which flags pass it on.
func checkPackageArg(arg string) error {
	name := module.Normalize(arg)
	if _, rest, found := strings.Cut(name, "::"); found {
		name = rest
	}
	err := module.CheckName(name, false)
	switch {
	case err == nil:
		return nil
	case strings.ContainsAny(arg, "<>~,") || strings.Contains(arg, "==") || strings.Contains(arg, "!="):
		return fmt.Errorf("%s: %w; give a version range with -n or -p", arg, err)
	}
	return fmt.Errorf("%s: %w", arg, err)
}

// checkImageDirPrefix refuses a prefix directly in an images directory whose
// filename is not the one name encodes to.
func checkImageDirPrefix(prefix, name string) error {
	abs, err := filepath.Abs(prefix)
	if err != nil {
		return nil
	}
	dir := filepath.Dir(abs)
	base := filepath.Base(abs)
	want := image.EncodeArtifactName(name)
	for _, d := range config.GetImageSearchPaths() {
		if filepath.Clean(d) == dir && base != want {
			return fmt.Errorf("--prefix %s is in an images directory, where the filename is the address: it must be %s.sqf to hold %s",
				prefix, want, name)
		}
	}
	return nil
}

// sourceBuildOptions are the build options the flags give one overlay: --name, which wins over a source's #TARGET:, and --desc.
func sourceBuildOptions() []build.Option {
	var opts []build.Option
	if createName != "" {
		opts = append(opts, build.WithName(createName))
	}
	if createDesc != "" {
		opts = append(opts, build.WithDescription(createDesc))
	}
	return opts
}

// prefixJobArgs are the create arguments that rebuild a --prefix script.
func prefixJobArgs(absPrefix, absFile string) []string {
	args := []string{"--prefix", absPrefix, "--file", absFile}
	if createName != "" {
		args = append(args, "--name", createName)
	}
	return args
}

// normalizedTargetName returns --name in catalog form.
//   - Any depth is allowed: a restore recreates the catalog's own names, and a data image is several levels deep (grch38/star/2.7.11b/gencode47-101).
//   - `/` becomes `--` in the filename and Normalize turns it back.
func normalizedTargetName() string {
	return module.Normalize(createName)
}

// isExternalBuildFile reports whether a file builds through the external-source
// path: a shell recipe or an Apptainer definition.
func isExternalBuildFile(path string) bool {
	return strings.HasSuffix(path, ".sh") ||
		strings.HasSuffix(path, ".bash") ||
		strings.HasSuffix(path, ".def")
}

// isForeignRoot reports whether path is an already-built container root — a
// .sif or an Apptainer sandbox directory — that FromForeignRoot packs
// directly rather than handing to Apptainer's own build.
func isForeignRoot(path string) bool {
	return utils.IsSif(path) || utils.IsSandboxDir(path)
}

// buildForeignSource imports a .sif or sandbox directory into targetPrefix,
// exiting on failure. outputDir holds the image and its scratch space.
func buildForeignSource(ctx context.Context, targetPrefix, source, outputDir string) {
	bo, err := build.FromForeignRoot(ctx, targetPrefix, source, outputDir, createUpdate, sourceBuildOptions()...)
	if err != nil {
		if errors.Is(err, tool.ErrCorrupt) {
			ExitWithError("cannot import %s: it is not a readable .sif image", utils.WorkingPath(source))
		}
		ExitWithError("cannot import %s: %v", utils.WorkingPath(source), err)
	}
	applyStoreOverflow(bo)
	if err := checkUpdate(bo.NameVersion(), bo.TargetOverlayPath()); err != nil {
		ExitWithError("%v", err)
	}

	graph, err := build.NewBuildGraph(ctx, []*build.BuildObject{bo}, outputDir,
		scheduler.Enabled(), createUpdate)
	if err != nil {
		ExitWithError("cannot plan the build: %v", err)
	}
	if err := graph.CheckInputOverrides(); err != nil {
		ExitWithError("%v", err)
	}
	steps := graph.Plan()
	if createDryRun {
		reportCreatePlan(steps)
		return
	}
	showPlan(steps)
	if err := inPrefixFolder(func() error { return graph.Run(ctx) }); err != nil {
		exitOnBuildError(err)
	}
	finishBuild(graph, builtCount(steps))
}

// applyStoreOverflow marks a build to be filed under its identity when --store
// was given.
func applyStoreOverflow(bo *build.BuildObject) {
	if !createStore {
		return
	}
	bo.SetStoreOverflow(true)
}

// checkFileFlags refuses what --file does not take: it is the only source of the one overlay it builds.
func checkFileFlags(args []string) error {
	switch {
	case createFile == "":
		return nil
	case createFrom != "":
		return errors.New("--file cannot be used with --from")
	case len(args) > 0:
		return fmt.Errorf("--file takes no packages: %s", strings.Join(args, " "))
	}
	return nil
}

// checkCondaInputs refuses --input for a build of Conda packages or of a Conda file, which has no inputs.
func checkCondaInputs() error {
	named := createName != "" || createPrefix != ""
	if len(createInputs) > 0 && createFrom == "" && (utils.IsCondaFile(createFile) || createFile == "" && named) {
		return errors.New("--input works only with a recipe, a script or a definition, not with Conda packages")
	}
	return nil
}

// checkUpdate refuses an --update that cannot replace the overlay at path. With --store the overlay stays as it is.
func checkUpdate(name, path string) error {
	if !createUpdate || createStore {
		return nil
	}
	return build.CheckUpdate(name, path)
}

// exitUnreadable exits with why a build could not be set up. A recipe that cannot be read says so itself, and anything else follows what.
func exitUnreadable(what string, err error) {
	var bad *notation.FileError
	switch {
	case errors.As(err, &bad):
		ExitWithError("%v", bad)
	case errors.Is(err, catalog.ErrSkippedRecipe):
		ExitWithError("%v", err)
	case errors.Is(err, recipe.ErrNoBuildPrefix):
		ExitWithError("%s: %v", what, recipe.ErrNoBuildPrefix)
	}
	ExitWithError("%s: %v", what, err)
}

// asTyped names the file of a parse error as the user typed it, when typed is the file at path.
func asTyped(err error, path, typed string) error {
	var bad *notation.FileError
	if abs, absErr := filepath.Abs(typed); typed == "" || absErr != nil || abs != path || !errors.As(err, &bad) {
		return err
	}
	return notation.InFile(typed, bad)
}

// buildExternalSource builds one script or definition into targetPrefix, exiting
// on failure. outputDir holds the image and its scratch space. jobArgs are the
// create arguments that rebuild it, for a script that a scheduler job is to run.
func buildExternalSource(ctx context.Context, targetPrefix, source string, isApptainer bool, outputDir string, jobArgs []string) {
	bo, err := build.FromExternalSource(ctx, targetPrefix, source, isApptainer, outputDir, createUpdate, sourceBuildOptions()...)
	if err != nil {
		exitUnreadable(utils.WorkingPath(source), asTyped(err, source, createFile))
	}
	applyStoreOverflow(bo)
	bo.SetJobArgs(jobArgs)
	if err := checkUpdate(bo.NameVersion(), bo.TargetOverlayPath()); err != nil {
		ExitWithError("%v", err)
	}

	// What the file declares installs where overlays do, and only its own overlay goes to the prefix.
	depsDir := outputDir
	if len(bo.Dependencies()) > 0 {
		depsDir = getWritableImagesDir()
	}

	graph, err := build.NewBuildGraph(ctx, []*build.BuildObject{bo}, depsDir,
		scheduler.Enabled(), createUpdate)
	if err != nil {
		ExitWithError("cannot plan the build: %v", err)
	}
	graph.SetJobFlags(createJobFlags())
	if err := graph.CheckInputOverrides(); err != nil {
		ExitWithError("%v", err)
	}
	steps := graph.Plan()
	if createDryRun {
		reportCreatePlan(steps)
		return
	}
	showPlan(steps)

	if err := inPrefixFolder(func() error { return graph.Run(ctx) }); err != nil {
		exitOnBuildError(err)
	}
	finishBuild(graph, builtCount(steps))
}

// runCreateWithName creates a single sqf with multiple packages or from a file
// Example: condatainer create -n myenv nvim nodejs
// Example: condatainer create -n myenv -f environment.yml
// Example: condatainer create -n myenv -f build.sh
func runCreateWithName(ctx context.Context, packages []string) {
	normalizedName := normalizedTargetName()
	imagesDir, copies := namedImagesDir(normalizedName)

	// Check if already exists, skip only when not updating.
	// --store is asking for a build filed under its own identity, so an installed
	// artifact of that name is what it expects to find, not a reason to stop.
	if !createUpdate && !createStore {
		if existingPath := copies[normalizedName]; existingPath != "" {
			installed := []build.PlannedStep{installedStep(normalizedName, existingPath)}
			if createDryRun {
				reportCreatePlan(installed)
			} else {
				showPlan(installed)
			}
			return
		}
	}

	utils.PrintDebug("[CREATE] Creating overlay with name: %s", createName)

	// A script or definition is not a conda input. It builds the same way --prefix
	// builds one, targeting the managed images dir instead of a path the user typed.
	if createFile != "" && !utils.IsCondaFile(createFile) {
		if !isForeignRoot(createFile) && !isExternalBuildFile(createFile) {
			ExitWithError("%s is not a .yml, .yaml, .txt, .sh, .bash, .def or .sif file, or a sandbox directory", createFile)
		}
		absFile, _ := filepath.Abs(createFile)
		targetPrefix := filepath.Join(imagesDir, strings.ReplaceAll(normalizedName, "/", "--"))
		if isForeignRoot(createFile) {
			buildForeignSource(ctx, targetPrefix, absFile, imagesDir)
		} else {
			buildExternalSource(ctx, targetPrefix, absFile, strings.HasSuffix(createFile, ".def"), imagesDir,
				[]string{"--name", createName, "--file", absFile})
		}
		return
	}

	// A Conda build of the -f file, or else of the packages as typed.
	var bo *build.BuildObject
	var err error
	if createFile != "" {
		absFile, _ := filepath.Abs(createFile)
		bo, err = build.NewCondaObjectWithSource(normalizedName, absFile, imagesDir, createUpdate, sourceBuildOptions()...)
		if err != nil {
			ExitWithError("%s: %v", createFile, err)
		}
	} else {
		bo, err = build.NewCondaObjectWithPackages(normalizedName, packages, imagesDir, createUpdate, sourceBuildOptions()...)
	}
	if err != nil {
		ExitWithError("%v", err)
	}
	applyStoreOverflow(bo)
	buildObject(ctx, bo)
}

// runCreateWithPrefix creates a sqf from external source file (.sh, .def, .yml)
// Example: condatainer create -p myprefix -f environment.yml
// Example: condatainer create -p myprefix -f build.sh
func runCreateWithPrefix(ctx context.Context) {
	absPrefix, _ := filepath.Abs(createPrefix)
	// Use the directory from prefix path as output directory
	outputDir := filepath.Dir(absPrefix)

	utils.PrintDebug("[CREATE] Creating overlay with prefix: %s", createPrefix)

	// Determine file type and create appropriate BuildObject
	if utils.IsCondaFile(createFile) {
		// Conda env/spec file - use NewCondaObjectWithSource
		absFile, _ := filepath.Abs(createFile)
		bo, err := build.NewCondaObjectWithSource(filepath.Base(absPrefix), absFile, outputDir, createUpdate, sourceBuildOptions()...)
		if err != nil {
			ExitWithError("%s: %v", createFile, err)
		}
		buildObject(ctx, bo)
	} else if isForeignRoot(createFile) {
		// Already-built .sif or sandbox directory
		absFile, _ := filepath.Abs(createFile)
		buildForeignSource(ctx, absPrefix, absFile, outputDir)
	} else if isExternalBuildFile(createFile) {
		// Shell script or apptainer def file
		absFile, _ := filepath.Abs(createFile)
		buildExternalSource(ctx, absPrefix, absFile, strings.HasSuffix(createFile, ".def"), outputDir,
			prefixJobArgs(absPrefix, absFile))
	} else {
		ExitWithError("%s is not a .yml, .yaml, .txt, .sh, .bash, .def or .sif file, or a sandbox directory", createFile)
	}
}

// runCreateWithPrefixAndPackages creates a conda sqf from packages at a custom prefix path.
// Example: condatainer create python=3.11 numpy -p /scratch/myenv
func runCreateWithPrefixAndPackages(ctx context.Context, packages []string) {
	absPrefix, _ := filepath.Abs(createPrefix)
	outputDir := filepath.Dir(absPrefix)
	baseName := filepath.Base(absPrefix)

	bo, err := build.NewCondaObjectWithPackages(baseName, packages, outputDir, createUpdate, sourceBuildOptions()...)
	if err != nil {
		ExitWithError("%v", err)
	}
	buildObject(ctx, bo)
}

// runCreateFromSource creates a sqf from an image URI, or from the archive or program of an app.
// Example: condatainer create --from docker://ubuntu:22.04 -n myubuntu
func runCreateFromSource(ctx context.Context) {
	var imagesDir, targetPrefix string
	if createPrefix != "" {
		imagesDir = getWritableImagesDir()
		targetPrefix, _ = filepath.Abs(createPrefix)
	} else {
		name := normalizedTargetName()
		imagesDir, _ = namedImagesDir(name)
		targetPrefix = filepath.Join(imagesDir, strings.ReplaceAll(name, "/", "--"))
	}

	source := createFrom
	isRemote := strings.Contains(source, "://")
	if !isRemote {
		source, _ = filepath.Abs(source)
		if err := utils.CheckFile(source); err != nil && !utils.IsSandboxDir(source) {
			ExitWithError("--from: %s %v", createFrom, err)
		}
		if isForeignRoot(source) || isExternalBuildFile(source) {
			ExitWithError("--from does not take a script, a definition, a .sif or a sandbox: use --file %s", createFrom)
		}
	}

	if fromArchive(source) {
		runCreateFromArchive(ctx, targetPrefix, source, imagesDir)
		return
	}

	buildExternalSource(ctx, targetPrefix, source, true, imagesDir, nil)
}

// inPrefixFolder runs a build with the folder of --prefix in place. A folder it created is removed again when the build fails.
func inPrefixFolder(run func() error) error {
	if createPrefix == "" {
		return run()
	}
	undo, err := makeOverlayParent(createPrefix)
	if err != nil {
		return err
	}
	if err := run(); err != nil {
		undo()
		return err
	}
	return nil
}

func exitOnBuildError(err error) {
	// Inner layers handle the "cancelled" messaging.
	if !isCancelled(err) {
		utils.PrintError("Build failed: %v", err)
	}
	exit(ExitCodeError)
}

// isCancelled reports whether a build ended because it was interrupted.
func isCancelled(err error) bool {
	return errors.Is(err, context.Canceled)
}
