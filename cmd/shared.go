package cmd

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"

	"github.com/condatainer/condatainer/internal/build"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/module"
	"github.com/condatainer/condatainer/internal/notation"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/runtime/container"
	"github.com/condatainer/condatainer/internal/runtime/mount"
	"github.com/condatainer/condatainer/internal/runtime/usage"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// ============================================================================
// Search / filter helpers shared by avail, list, and remove
// ============================================================================

// searchSyntaxHint is the search-syntax note in the help of every command that searches names.
const searchSyntaxHint = `Search terms:
- Match by substring. Several terms must all match (AND).
- Wildcards (*, ?) and regex also work.`

// formatDescription wraps prose at word boundaries and indents every line.
// A width of 0 keeps it on one line.
// Long individual words are left intact rather than split.
func formatDescription(description string, indent, width int) string {
	words := strings.Fields(description)
	if len(words) == 0 {
		return ""
	}

	prefix := strings.Repeat(" ", indent)
	if width <= 0 {
		return prefix + strings.Join(words, " ")
	}
	available := max(width-indent, 1)
	lines := make([]string, 0, 1)
	line := words[0]
	for _, word := range words[1:] {
		if len(line)+1+len(word) <= available {
			line += " " + word
			continue
		}
		lines = append(lines, prefix+line)
		line = word
	}
	lines = append(lines, prefix+line)
	return strings.Join(lines, "\n")
}

// SearchMode describes how a SearchQuery matches candidate names.
type SearchMode int

const (
	SearchModeAnd     SearchMode = iota // all terms must substring-match (default)
	SearchModeExact                     // each term is an exact full-name match (OR across terms)
	SearchModePattern                   // single term compiled as regex (wildcard or literal regex)
)

// SearchQuery holds the compiled, normalised search state for one command invocation.
type SearchQuery struct {
	Raw     []string // normalised (lowercased) terms
	Mode    SearchMode
	pattern *regexp.Regexp // set only when Mode == SearchModePattern
}

// NewSearchQuery builds a SearchQuery from normalised filter terms. exactLookup(term)
// reports a case-insensitive exact full name in the candidate set, or is nil to skip it.
//
// Detection order (single term):
//  1. exactLookup match            → SearchModeExact
//  2. regex metacharacters present → SearchModePattern (regex)
//  3. '*' or '?' present           → SearchModePattern (wildcard anchored)
//  4. plain string                 → SearchModeAnd (substring)
//
// Multiple terms: full names when exactLookup knows any of them, else substrings.
func NewSearchQuery(filters []string, exactLookup func(string) bool) *SearchQuery {
	q := &SearchQuery{Raw: filters}
	if len(filters) == 0 {
		q.Mode = SearchModeAnd
		return q
	}

	if len(filters) > 1 {
		if exactLookup != nil && slices.ContainsFunc(filters, exactLookup) {
			q.Mode = SearchModeExact
		} else {
			q.Mode = SearchModeAnd
		}
		return q
	}

	// Single term
	term := filters[0]

	// 1. Exact lookup takes highest priority
	if exactLookup != nil && exactLookup(term) {
		q.Mode = SearchModeExact
		return q
	}

	// 2. Regex metacharacters before wildcard check (e.g. ^term.*another)
	if strings.ContainsAny(term, `^$([+{|`) {
		re, err := regexp.Compile("(?i)" + term)
		if err != nil {
			reason := err.Error()
			var bad *syntax.Error
			if errors.As(err, &bad) {
				reason = bad.Code.String()
			}
			utils.PrintWarning("%q is not a valid pattern: %s. It is matched as plain text.", term, reason)
			q.Mode = SearchModeAnd
			return q
		}
		q.Mode = SearchModePattern
		q.pattern = re
		return q
	}

	// 3. Wildcard (* or ?)
	if strings.ContainsAny(term, "*?") {
		q.Mode = SearchModePattern
		q.pattern = regexp.MustCompile("(?i)^" + wildcardToRegex(term) + "$")
		return q
	}

	// 4. Plain substring
	q.Mode = SearchModeAnd
	return q
}

// wildcardToRegex converts a glob-style wildcard pattern to a regex fragment.
// '*' → '.*', '?' → '.', all other characters are escaped.
func wildcardToRegex(term string) string {
	var sb strings.Builder
	for _, ch := range term {
		switch ch {
		case '*':
			sb.WriteString(".*")
		case '?':
			sb.WriteByte('.')
		default:
			sb.WriteString(regexp.QuoteMeta(string(ch)))
		}
	}
	return sb.String()
}

// Matches reports whether name satisfies the query.
func (q *SearchQuery) Matches(name string) bool {
	if len(q.Raw) == 0 {
		return true
	}
	switch q.Mode {
	case SearchModePattern:
		return q.pattern.MatchString(name)
	case SearchModeExact:
		nameLower := strings.ToLower(name)
		for _, term := range q.Raw {
			if nameLower == term {
				return true
			}
		}
		return false
	default: // SearchModeAnd
		nameLower := strings.ToLower(name)
		for _, term := range q.Raw {
			if !strings.Contains(nameLower, term) {
				return false
			}
		}
		return true
	}
}

// noInstalledMatch is what a listing of installed overlays says when a search finds none.
const noInstalledMatch = "No installed overlays match the provided search terms."

// newInstalledQuery is the query of a listing of installed overlays. Several
// terms are full names when any is one of names, or its form without
// distro. distro is lowercase.
func newInstalledQuery(filters []string, names iter.Seq[string], distro string) *SearchQuery {
	if len(filters) < 2 {
		return NewSearchQuery(filters, nil)
	}
	installed := map[string]bool{}
	for name := range names {
		lower := strings.ToLower(name)
		installed[lower] = true
		installed[module.ShortForm(distro, lower)] = true
	}
	return NewSearchQuery(filters, func(term string) bool { return installed[term] })
}

// MatchesInstalled is Matches for an installed name, which may also match in its
// form without distro. Both are lowercase.
func (q *SearchQuery) MatchesInstalled(name, distro string) bool {
	if q.Matches(name) {
		return true
	}
	alias := module.ShortForm(distro, name)
	return alias != name && q.Matches(alias)
}

// MatchesOrAlias is like Matches but, in exact mode only, also accepts alias as an
// alternative name (e.g. "rstudio-server" for "ubuntu24/rstudio-server").
// Pass an empty alias to skip the alias check.
func (q *SearchQuery) MatchesOrAlias(name, alias string) bool {
	if q.Matches(name) {
		return true
	}
	if q.Mode == SearchModeExact && alias != "" {
		return q.Matches(alias)
	}
	return false
}

// MatchesOrAliasWithText is MatchesOrAlias extended to a secondary field such as a description; an empty text skips it.
//   - In AND mode each term may match either field, so "cellranger index" matches a tool described as an index.
//   - Other modes test each field alone, since a concatenation would break anchored patterns like "*server".
func (q *SearchQuery) MatchesOrAliasWithText(name, alias, text string) bool {
	if q.MatchesOrAlias(name, alias) {
		return true
	}
	if text == "" {
		return false
	}
	if q.Mode != SearchModeAnd {
		return q.Matches(text)
	}
	nameLower := strings.ToLower(name)
	textLower := strings.ToLower(text)
	for _, term := range q.Raw {
		if !strings.Contains(nameLower, term) && !strings.Contains(textLower, term) {
			return false
		}
	}
	return true
}

// normalizeFilters lowercases and normalises a slice of raw user-supplied filter strings.
func normalizeFilters(filters []string) []string {
	normalized := make([]string, 0, len(filters))
	for _, filter := range filters {
		trimmed := strings.TrimSpace(filter)
		if trimmed == "" {
			continue
		}
		normalized = append(normalized, strings.ToLower(module.Normalize(trimmed)))
	}
	return normalized
}

// configBinds returns the configured binds and the CNT_BIND binds, with their variables filled in.
//   - One that is no bind, uses a variable that cannot be used, or names a host path missing here is skipped with a warning, since the same config serves hosts that differ.
//   - They go after the automatic binds and before --bind, so an explicit flag wins.
func configBinds() []string {
	binds, skipped := resolveConfigBinds()
	for _, reason := range skipped {
		utils.PrintWarning("Bind %s", reason)
	}
	return binds
}

// resolveConfigBinds is configBinds with nothing printed. skipped says why each bind left out was.
func resolveConfigBinds() (binds, skipped []string) {
	for _, spec := range slices.Concat(container.Binds(), container.EnvBinds()) {
		bind, err := mount.ParseVarBind(spec)
		if err == nil {
			bind, err = bind.Fill(os.LookupEnv)
		}
		if err != nil {
			skipped = append(skipped, fmt.Sprintf("%s skipped: %v", spec, err))
			continue
		}
		if err := utils.CheckPath(bind.Host); err != nil {
			skipped = append(skipped, fmt.Sprintf("%s skipped: %s %v", spec, bind.Host, err))
			continue
		}
		binds = append(binds, bind.String())
	}
	return binds, skipped
}

// errNotEnvSetting marks a --env value that sets no variable.
var errNotEnvSetting = errors.New("not KEY=VALUE")

// checkFlagEnv refuses a --env value with no name or no =. An empty value sets nothing and is allowed.
func checkFlagEnv(values []string) error {
	for _, v := range values {
		if name, _, ok := strings.Cut(strings.TrimSpace(v), "="); v != "" && (!ok || name == "") {
			return fmt.Errorf("--env %q: %w", v, errNotEnvSetting)
		}
	}
	return nil
}

var (
	errNoEval = errors.New("--no-eval cannot be used: CondaTainer needs Apptainer to evaluate PATH")
	errCompat = errors.New("--compat cannot be used: it turns on --no-eval")
	// Fakeroot with a writable .img fails to mount, or leaves files of root in it.
	errFakeroot = errors.New("--fakeroot is not supported. To install system packages, write a .def file and build it with `condatainer create -f`")
)

// refuseApptainerFlags refuses the Apptainer flags that leave the container without a PATH, and fakeroot. One set to false is allowed.
func refuseApptainerFlags(apptainerFlags []string) error {
	refused := map[string]error{"--no-eval": errNoEval, "--compat": errCompat, "--fakeroot": errFakeroot}
	for _, flag := range apptainerFlags {
		name, value, _ := strings.Cut(flag, "=")
		if on, err := strconv.ParseBool(value); err == nil && !on {
			continue
		}
		if strings.HasPrefix(name, "-f") { // alone or joined, as in -fc
			name = "--fakeroot"
		}
		if err := refused[name]; err != nil {
			return err
		}
	}
	return nil
}

// flagBinds checks the --bind values, in which a $ is part of a path, and returns each in full.
func flagBinds(values []string) ([]string, error) {
	out := make([]string, len(values))
	for i, v := range values {
		bind, err := mount.ParseBind(v)
		if err != nil {
			return nil, fmt.Errorf("--bind %q: %w", v, err)
		}
		out[i] = bind.String()
	}
	return out, nil
}

// CommonFlags holds the common flags used by exec
type CommonFlags struct {
	Overlays    []string
	WritableImg bool
	EnvSettings []string
	BindPaths   []string
}

// ResolveFlagAlias copies the value of an alias flag onto its canonical flag when the user set the alias but not the canonical name.
//   - Both flags must be registered against separate variables so that an explicit `--alias=false` is honoured; when both are given, the canonical flag wins.
//   - Call it before reading the bound value.
func ResolveFlagAlias(cmd *cobra.Command, canonical, alias string) {
	f := cmd.Flags()
	if !f.Changed(alias) || f.Changed(canonical) {
		return
	}
	if aliasFlag := f.Lookup(alias); aliasFlag != nil {
		f.Set(canonical, aliasFlag.Value.String()) //nolint:errcheck
	}
}

// RegisterCommonFlags registers common flags on a cobra command
func RegisterCommonFlags(cmd *cobra.Command, flags *CommonFlags) {
	cmd.Flags().StringSliceVarP(&flags.Overlays, "overlay", "o", nil, "Overlay to load, a name or a file (repeatable)")
	cmd.Flags().BoolVarP(&flags.WritableImg, "writable", "w", false, "Mount .img overlays as writable (default: read-only)")
	cmd.Flags().StringArrayVar(&flags.EnvSettings, "env", nil, "Set environment variable KEY=VALUE (repeatable)")
	cmd.Flags().StringSliceVar(&flags.BindPaths, "bind", nil, "Bind mount HOST[:CONTAINER[:ro|rw]] (repeatable)")

	// Register completions
	cmd.RegisterFlagCompletionFunc("overlay", overlayFlagCompletion(true))

	// Stop flag parsing after the first positional argument
	cmd.Flags().SetInterspersed(false)

	// Allow unknown flags to pass through (for apptainer)
	cmd.FParseErrWhitelist.UnknownFlags = true
}

// flagTokens maps every flag a command registered, as it is typed (--name and -s), to whether a value follows it as the next argument.
//   - ParseCommandArgs and parseEArgs read os.Args themselves to recover the flags cobra dropped for Apptainer, so they need the command's own flags to tell the two apart.
//   - A flag is known once it is registered, so a new flag needs no change here.
func flagTokens(cmd *cobra.Command) map[string]bool {
	cmd.InheritedFlags() // merges the parents' persistent flags into cmd.Flags()
	tokens := map[string]bool{}
	cmd.Flags().VisitAll(func(f *pflag.Flag) {
		takesValue := f.NoOptDefVal == ""
		tokens["--"+f.Name] = takesValue
		if f.Shorthand != "" {
			tokens["-"+f.Shorthand] = takesValue
		}
	})
	return tokens
}

// ownFlag reports whether arg is one of the command's own flags, and whether the next argument is its value.
//   - Joined short flags (-wo) are read letter by letter, as cobra reads them. The first one that takes a value ends them.
//   - rest is the letters among them that are not the command's own, as one argument for Apptainer, or "".
func ownFlag(tokens map[string]bool, arg string) (own, valueFollows bool, rest string) {
	if takesValue, ok := tokens[arg]; ok {
		return true, takesValue, ""
	}
	if name, _, hasValue := strings.Cut(arg, "="); hasValue {
		if _, ok := tokens[name]; ok {
			return true, false, ""
		}
	}
	if len(arg) < 3 || arg[0] != '-' || arg[1] == '-' {
		return false, false, ""
	}
	if _, ok := tokens[arg[:2]]; !ok {
		return false, false, ""
	}
	var others string
	for i := 1; i < len(arg) && !valueFollows; i++ {
		takesValue, ok := tokens["-"+arg[i:i+1]]
		if !ok {
			others += arg[i : i+1]
			continue
		}
		last := i == len(arg)-1
		if !last && (takesValue || arg[i+1] == '=') {
			break // the rest of arg is the value
		}
		valueFollows = takesValue
	}
	if others != "" {
		rest = "-" + others
	}
	return true, valueFollows, rest
}

// Exit codes used by various commands
const (
	// Generic error code
	ExitCodeError = 1
	// Returned when jobs were submitted to a scheduler (overlays will be created asynchronously)
	ExitCodeJobsSubmitted = config.ExitCodeJobsSubmitted
)

// ExitIfJobsSubmitted exits the process with ExitCodeJobsSubmitted if a scheduler
// submission was requested and the graph shows job IDs were created.
func ExitIfJobsSubmitted(graph *build.BuildGraph) {
	if scheduler.Enabled() && graph != nil && len(graph.GetJobIDs()) > 0 {
		utils.PrintNote("%s submitted; exiting with code %d",
			utils.Count(len(graph.GetJobIDs()), "scheduler job"), ExitCodeJobsSubmitted)
		exit(ExitCodeJobsSubmitted)
	}
}

// exit ends the process with code, after the usage line a command asked for.
//   - os.Exit skips deferred calls, so every exit that follows work goes through here.
func exit(code int) {
	usage.Finish()
	os.Exit(code)
}

// ExitWithError prints an error and exits with ExitCodeError
func ExitWithError(format string, a ...interface{}) {
	utils.PrintError(format, a...)
	exit(ExitCodeError)
}

// ParseCommandArgs parses arguments from os.Args after cmd's name
// Returns: commands (positional args), apptainerFlags (unknown flags for apptainer)
func ParseCommandArgs(cmd *cobra.Command) ([]string, []string) {
	subcommand := cmd.Name()

	// Find where subcommand appears in os.Args
	cmdIdx := -1
	for i, arg := range os.Args {
		if arg == subcommand {
			cmdIdx = i
			break
		}
	}

	if cmdIdx == -1 {
		// Fallback: no args found
		return nil, nil
	}

	args := os.Args[cmdIdx+1:]
	start, apptainerFlags := commandStart(flagTokens(cmd), args)
	return args[start:], apptainerFlags
}

// commandStart finds the command in the arguments of exec: the index of its first word, or len(args) with no command.
//   - A flag before it that is not the command's own is for Apptainer. It must use the --flag=value form.
func commandStart(tokens map[string]bool, args []string) (start int, apptainerFlags []string) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if own, valueFollows, rest := ownFlag(tokens, arg); own {
			if rest != "" {
				apptainerFlags = append(apptainerFlags, rest)
			}
			if valueFollows {
				i++ // Skip value
			}
			continue
		}
		if !strings.HasPrefix(arg, "-") {
			return i, apptainerFlags
		}
		apptainerFlags = append(apptainerFlags, arg)
	}
	return len(args), apptainerFlags
}

// ensureRootBaseImage resolves the root a caller did not name: the standing project's
// locked one, else the configured default, built first when none is installed.
//
//   - It returns "" when overlays already names a root (container.HasRequestedRoot). Setup uses the first root-eligible overlay, and building the default would be wasted work or a needless failure.
//   - Every root is named through the requested overlays.
//   - projectBaseImage is tried first, so `exec`, `e` and `run` resolve the same root in the same project.
func ensureRootBaseImage(ctx context.Context, overlays []string) (string, error) {
	if container.HasRequestedRoot(overlays) {
		return "", nil
	}
	if path, err := projectBaseImage(ctx); path != "" || err != nil {
		return path, err
	}
	return build.ResolveBase(ctx)
}

// previewRootBaseImage is ensureRootBaseImage's read-only counterpart, for a
// dry run that must report the root a real run would use without building
// anything missing: config.GetBaseImage() only ever finds, never builds.
func previewRootBaseImage(ctx context.Context, overlays []string) (string, error) {
	if container.HasRequestedRoot(overlays) {
		return "", nil
	}
	if path, err := projectBaseImage(ctx); path != "" || err != nil {
		return path, err
	}
	return config.GetBaseImage()
}

// PrepareCommandAndHidePrompt prepares the command array and determines if prompt should be hidden
// If commands is empty, defaults to ["bash"] with hidePrompt=false
// If commands has 1 element, returns hidePrompt=false
// Otherwise returns hidePrompt=true
func PrepareCommandAndHidePrompt(commands []string) ([]string, bool) {
	hidePrompt := true
	if len(commands) == 0 {
		commands = []string{"bash"}
		hidePrompt = false
	} else if len(commands) == 1 {
		hidePrompt = false
	}
	return commands, hidePrompt
}

// ============================================================================
// Shell Completion Functions
// ============================================================================

// overlayFlagCompletion returns completion function for -o/--overlay flag
func overlayFlagCompletion(includeImg bool) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return overlaySuggestions(includeImg, toComplete)
	}
}

// The extensions of the files a command takes, without the dot, as the shell filters by them.
var (
	imgExts        = []string{"img", "ext3"}
	sqfExts        = []string{"sqf", "sqsh", "squashfs"}
	condaFileExts  = []string{"yml", "yaml", "txt"}
	recipeFileExts = []string{"sh", "bash", "def"} // what create -f builds from besides a Conda file
)

// completeFiles completes folders and the files with one of the extensions. The files are not opened.
func completeFiles(exts []string) cobra.CompletionFunc {
	return cobra.FixedCompletions(exts, cobra.ShellCompDirectiveFilterFileExt)
}

// completeFileArgs completes each argument with its own extensions, and nothing after the last one.
//   - An argument with none completes folders only.
func completeFileArgs(exts ...[]string) cobra.CompletionFunc {
	return func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		switch n := len(args); {
		case n >= len(exts):
			return nil, cobra.ShellCompDirectiveNoFileComp
		case len(exts[n]) == 0:
			return nil, cobra.ShellCompDirectiveFilterDirs
		default:
			return completeFiles(exts[n])(cmd, args, toComplete)
		}
	}
}

// completeOverlayArg completes the overlay argument of top-level info/export
// with installed overlay names and local .sqf/.img files. The 'overlay *'
// subcommands use completeFileArgs (files only).
func completeOverlayArg(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return overlaySuggestions(true, toComplete)
}

// overlaySuggestions completes installed overlays, with the default distro's
// short forms, and local overlay files when includeImg.
func overlaySuggestions(includeImg bool, toComplete string) ([]string, cobra.ShellCompDirective) {
	return overlayChoices(includeImg, true, toComplete)
}

// overlayChoices is overlaySuggestions, with the short forms and the standing project's pinned names only when aliases.
//   - Names come from the directory listing and the project's lock. No image is opened.
//   - It scans unaliased: container.InstalledOverlays keys bare names by the configured default_distro, which is wrong to suggest in a project that selected another one. addDistroAliasChoices adds the project-aware aliases instead.
//   - A pinned name is offered even when nothing installed answers to it, since a project resolves it through its pin.
//   - The picker opens only when a name is among the choices, never for files alone.
func overlayChoices(includeImg, aliases bool, toComplete string) ([]string, cobra.ShellCompDirective) {
	scan, err := image.ScanOverlays(image.ScanOptions{})
	if err != nil {
		return nil, cobra.ShellCompDirectiveError
	}
	installed := image.Names(scan)
	distro := ""
	if aliases {
		var pinned []string
		distro, pinned = completionProject()
		for _, name := range pinned {
			installed[name] = true
		}
	}

	choices := map[string]struct{}{}
	for name := range installed {
		if toComplete == "" || strings.HasPrefix(name, toComplete) {
			choices[name] = struct{}{}
		}
	}

	if aliases {
		addDistroAliasChoices(distro, installed, choices, toComplete)
	}

	directive := cobra.ShellCompDirectiveNoFileComp
	if len(choices) > 0 {
		directive |= directivePicker
	}
	for _, candidate := range localOverlaySuggestions(toComplete, includeImg) {
		choices[candidate] = struct{}{}
	}

	return slices.Sorted(maps.Keys(choices)), directive
}

// findLocalFilesWithFilter is a shared helper for finding local files recursively
// Includes directories for navigation and recursively finds files up to maxDepth
func findLocalFilesWithFilter(toComplete string, maxDepth int, fileFilter func(name string) bool) []string {
	pathDir, _ := filepath.Split(toComplete)
	dirForRead := pathDir
	if dirForRead == "" {
		dirForRead = "."
	}

	suggestions := []string{}

	// Recursively find files up to maxDepth
	var findFiles func(dir string, prefix string, currentDepth int)
	findFiles = func(dir string, prefix string, currentDepth int) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}

		for _, entry := range entries {
			name := entry.Name()

			// Skip hidden files/directories (starting with .)
			if strings.HasPrefix(name, ".") {
				continue
			}

			candidate := name
			if prefix != "" {
				candidate = prefix + name
			}

			if entry.IsDir() {
				// Recurse into subdirectories if within depth limit (don't add directories to suggestions)
				if currentDepth < maxDepth {
					findFiles(filepath.Join(dir, name), candidate+"/", currentDepth+1)
				}
			} else {
				// Apply file filter
				if fileFilter(name) {
					if toComplete == "" || strings.HasPrefix(candidate, toComplete) {
						suggestions = append(suggestions, candidate)
					}
				}
			}
		}
	}

	findFiles(dirForRead, pathDir, 0)
	return suggestions
}

// localOverlaySuggestions returns local overlay files (for -o flag)
// Includes directories for navigation and recursively finds files up to 1 level deep
func localOverlaySuggestions(toComplete string, includeImg bool) []string {
	return findLocalFilesWithFilter(toComplete, 1, func(name string) bool {
		// Filter based on file type. .sif is root-only, same as .img, so it
		// rides the same includeImg gate.
		if !utils.IsOverlay(name) && !utils.IsSif(name) {
			return false
		}

		if (utils.IsImg(name) || utils.IsSif(name)) && !includeImg {
			// Skip .img/.sif files when includeImg is false
			return false
		}

		return true
	})
}

// addDistroAliasChoices adds "<name>" for each name of the form "<distro>/<name>", where distro is the project's selected root when standing in one, else the configured default.
//   - The name decides, not the image's type. An image under the prefix that is not an OS layer gets one too.
//   - Only full names are offered, never one without its version. exec accepts shorter ones than completion suggests.
//   - A suggestion is a hint. exec resolves the name again, and its installed-name fallback uses the configured default distro, so the two can differ there.
func addDistroAliasChoices(distro string, installed map[string]bool, choices map[string]struct{}, toComplete string) {
	if distro == "" {
		return
	}
	for name := range installed {
		alias := module.ShortForm(distro, name)
		if alias == name {
			continue
		}
		if toComplete == "" || strings.HasPrefix(alias, toComplete) {
			choices[alias] = struct{}{}
		}
	}
}

// requireNotBuildRecipe refuses a build recipe, which expands $CNT_BUILD_PREFIX and is built, not run.
func requireNotBuildRecipe(path string) error {
	text, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("cannot read %s: %w", path, err)
	}
	if lock.IsBuildRecipe(text) {
		return fmt.Errorf("%s is a build recipe; build it with `condatainer create -f %s`", path, path)
	}
	return nil
}

// requireTextScript refuses a file that is not text, such as a writable overlay image or archive
// passed where a script is expected.
func requireTextScript(path string) error {
	text, err := utils.IsTextFile(path)
	if err != nil {
		return fmt.Errorf("cannot read %s: %w", path, err)
	}
	switch {
	case text:
		return nil
	case utils.IsImg(path):
		return fmt.Errorf("%s is not a text file; to check an overlay, run `condatainer overlay check %s`", path, path)
	case utils.IsSqf(path):
		return fmt.Errorf("%s is not a text file; to check an overlay, run `condatainer inspect %s --validate`", path, path)
	}
	return fmt.Errorf("%s is not a text file", path)
}

// requireFormat refuses an overlay file whose content is not what its extension says.
func requireFormat(path string) error {
	if err := container.CheckFormat(path); err != nil {
		return fmt.Errorf("%s %w", displayPath(path), err)
	}
	return nil
}

// checkPrefix refuses a --prefix that names no .sqf file: a path that ends in /, a bare .sqf, or another image extension.
func checkPrefix(prefix string) error {
	if prefix == "" {
		return nil
	}
	base := filepath.Base(prefix)
	switch stem := strings.TrimSuffix(base, ".sqf"); {
	case strings.HasSuffix(prefix, string(filepath.Separator)), stem == ".", stem == "..":
		return fmt.Errorf("--prefix %s is a folder; give the path of a file", prefix)
	case base == ".sqf":
		return fmt.Errorf("--prefix %s has no file name before .sqf", prefix)
	case utils.IsImg(base) || utils.IsSif(base):
		return fmt.Errorf("--prefix %s: the overlay is written as a .sqf file", prefix)
	}
	return nil
}

// checkPrefixFile refuses to write an overlay at path when it could not be mounted from there, or a folder or a file that is not SquashFS is there.
func checkPrefixFile(path string) error {
	if abs, err := filepath.Abs(path); err == nil {
		if err := container.CheckOverlayPath(abs); err != nil {
			return err
		}
	}
	if utils.DirExists(path) {
		return fmt.Errorf("%s is a folder; give the path of a file", displayPath(path))
	}
	if err := requireFormat(path); err != nil {
		return fmt.Errorf("cannot replace a file that is not an overlay: %w", err)
	}
	return nil
}

// requireInterpreterLine refuses a script whose first line is not an interpreter line `run` accepts.
func requireInterpreterLine(path string) error {
	if err := notation.CheckShebangFile(path); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}
