package cmd

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	artifactcache "github.com/condatainer/condatainer/internal/artifact/cache"
	"github.com/condatainer/condatainer/internal/artifact/meta"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/image"
	"github.com/condatainer/condatainer/internal/report"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

var (
	removeJSON    bool
	removePreview bool // --json without -y: report what would be removed
)

var (
	errNotOverlayFile   = errors.New("not an overlay file")
	errFilesAndNames    = errors.New("overlay files and installed names cannot be removed together")
	errLayerWithFiles   = errors.New("--layer is for installed overlays, not files")
	errNoInstalledMatch = errors.New("no installed overlays match")
	errSeveralLayers    = errors.New("installed in several layers; choose one with --layer")
	errFolderReadOnly   = errors.New("its folder is not writable")
)

var removeCmd = &cobra.Command{
	// The second usage line is indented as cobra indents the first.
	Use: `remove [flags] <terms...>
  condatainer remove [flags] <files...>`,
	Aliases: []string{"rm", "uninstall"},
	Short:   "Remove installed overlays or overlay files",
	Long: `Remove installed overlays by name or search, or overlay files by path.

- It asks before removing.
- An overlay that is in use or write-protected is kept.
- It exits with an error if anything is kept.

Installed overlays:
- If any term is an installed name, each term is one full name.
- Otherwise the terms are a search.

Overlay files (.sqf, .img, .sif):
- Use this instead of plain rm, which deletes an overlay that is in use.
- The .env file next to an overlay is removed with it.

` + searchSyntaxHint,
	Example: `  condatainer remove cellranger/9.0.1  # One version
  condatainer remove cellranger/9.0.1 cellranger/8.0.1
  condatainer remove cellranger        # Every version of cellranger
  condatainer remove cellranger 9      # AND search (multiple terms)
  condatainer remove 'cell*'           # Wildcard

  condatainer remove env.img           # A file in this folder
  condatainer remove old/env.img old/tools.sqf`,
	Args:         cobra.MinimumNArgs(1),
	SilenceUsage: true,
	RunE:         runRemove,
}

func init() {
	rootCmd.AddCommand(removeCmd)
	removeCmd.ValidArgsFunction = completeRemove
	jsonFlag(removeCmd.Flags(), &removeJSON)
	layerFlag(removeCmd, new(string), "Limit to a layer", "")
}

// imageDirsOfLayer returns the images directories of the layer a --layer value names.
// A layer whose root is not configured has none, which is an error rather than an empty list.
func imageDirsOfLayer(name string) ([]string, error) {
	layer, err := config.ParseDataLayer(name)
	if err != nil {
		return nil, err
	}
	dirs := config.FilterDirsByLayer(config.GetImageSearchPaths(), layer)
	if len(dirs) == 0 {
		return nil, fmt.Errorf("the %s layer is not configured", layer)
	}
	return dirs, nil
}

// scopedImageDirs returns the image search paths, narrowed to --layer when it is set.
// It exits on an error, so an empty result never reads as "no overlays installed".
func scopedImageDirs(cmd *cobra.Command) []string {
	loc, _ := cmd.Flags().GetString("layer")
	if loc == "" {
		return config.GetImageSearchPaths()
	}
	dirs, err := imageDirsOfLayer(loc)
	if err != nil {
		ExitWithError("%v", err)
	}
	return dirs
}

// isScoped reports whether the user restricted the operation to a layer.
func isScoped(cmd *cobra.Command) bool {
	loc, _ := cmd.Flags().GetString("layer")
	return loc != ""
}

// overlayFiles completes overlay files and folders, by extension.
var overlayFiles = completeFiles(slices.Concat(sqfExts, imgExts, []string{"sif"}))

// completeRemove completes installed names or overlay files, never both, since
// a removal cannot mix them.
//   - The first argument is a file when it looks like a path or no installed name starts with it. The others follow its kind.
//   - With --layer only the names of that layer complete.
func completeRemove(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	first, scoped := len(args) == 0, isScoped(cmd)
	isFile := !first && (utils.IsOverlay(args[0]) || utils.IsSif(args[0])) ||
		first && toComplete != "" && strings.ContainsRune("./~", rune(toComplete[0]))
	if !isFile {
		if names := removableNames(cmd, toComplete); len(names) > 0 {
			return names, cobra.ShellCompDirectiveNoFileComp | directivePicker
		}
	}
	if scoped || !first && !isFile {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return overlayFiles(cmd, args, toComplete)
}

// removableNames returns the installed names that start with prefix, with their
// forms without the default distro, limited to --layer when it is set.
func removableNames(cmd *cobra.Command, prefix string) []string {
	var dirs []string
	if layer, _ := cmd.Flags().GetString("layer"); layer != "" {
		var err error
		if dirs, err = imageDirsOfLayer(layer); err != nil {
			return nil
		}
	}
	// An unreadable directory only costs the names in it.
	scan, _ := image.ScanOverlays(image.ScanOptions{Dirs: dirs})
	installed := image.Names(scan)
	names := map[string]struct{}{}
	for name := range installed {
		if strings.HasPrefix(name, prefix) {
			names[name] = struct{}{}
		}
	}
	addDistroAliasChoices(projectDefaultDistro(), installed, names, prefix)
	return slices.Sorted(maps.Keys(names))
}

func runRemove(cmd *cobra.Command, args []string) error {
	removePreview = previewOnly(removeJSON)
	// Overlay files are given by path, anything else is a search term.
	var files []string
	var searchArgs []string
	for _, arg := range args {
		switch {
		case utils.IsOverlay(arg) || utils.IsSif(arg):
			files = append(files, arg)
		case looksLikePath(arg):
			return fmt.Errorf("%s: %w", arg, errNotOverlayFile)
		default:
			searchArgs = append(searchArgs, arg)
		}
	}
	if len(files) > 0 && len(searchArgs) > 0 {
		return errFilesAndNames
	}
	if len(files) > 0 {
		if isScoped(cmd) {
			return errLayerWithFiles
		}
		return removeExternalOverlays(cmd, files)
	}

	terms := normalizeFilters(searchArgs)

	// Resolve names within the scoped directories, so a copy shadowed by a
	// higher-priority layer is reachable via --layer.
	scan, err := image.ScanOverlays(image.ScanOptions{Dirs: scopedImageDirs(cmd)})
	if err != nil {
		// An unreadable directory costs the overlays in it, not the command.
		utils.PrintWarning("%v", err)
	}
	installedOverlays := image.FirstPaths(scan)

	// With an installed name among the terms, each selects by full name; otherwise they are a search.
	distroLower := strings.ToLower(projectDefaultDistro())
	distroPrefix := distroLower + "/"
	installedLower := make(map[string]bool, len(installedOverlays))
	for name := range installedOverlays {
		lower := strings.ToLower(name)
		installedLower[lower] = true
		if distroLower != "" {
			if alias, ok := strings.CutPrefix(lower, distroPrefix); ok {
				installedLower[alias] = true
			}
		}
	}
	query := NewSearchQuery(terms, func(term string) bool { return installedLower[term] })

	var filtered []string
	for name := range installedOverlays {
		var alias string
		if distroLower != "" {
			if a, ok := strings.CutPrefix(strings.ToLower(name), distroPrefix); ok {
				alias = a
			}
		}
		if query.MatchesOrAlias(name, alias) {
			filtered = append(filtered, name)
		}
	}
	sort.Strings(filtered)

	// Warn about terms that matched nothing in exact mode
	var notFound []string
	if query.Mode == SearchModeExact {
		for _, term := range query.Raw {
			found := false
			for _, name := range filtered {
				lower := strings.ToLower(name)
				if lower == term {
					found = true
					break
				}
				if distroLower != "" {
					if alias, ok := strings.CutPrefix(lower, distroPrefix); ok && alias == term {
						found = true
						break
					}
				}
			}
			if !found {
				utils.PrintWarning("%s is not installed.", term)
				notFound = append(notFound, term)
			}
		}
	}

	if len(filtered) == 0 {
		if removeJSON {
			return finishOverlayRemoval(cmd, nil, nil)
		}
		return errNoInstalledMatch
	}

	paths := make([]string, len(filtered))
	for i, name := range filtered {
		paths[i] = installedOverlays[name]
	}
	return deleteOverlays(cmd, paths, true, notFound)
}

// looksLikePath reports whether arg is written as a path. A name can hold a slash, so an absolute one must exist.
func looksLikePath(arg string) bool {
	for _, prefix := range []string{"./", "../", "~/"} {
		if strings.HasPrefix(arg, prefix) {
			return true
		}
	}
	return arg == "." || arg == ".." || filepath.IsAbs(arg) && utils.CheckPath(arg) == nil
}

// removalItem is something to remove: an installed name with its file, or a
// file given by path.
type removalItem struct {
	name string
	path string
}

func (it removalItem) label() string {
	if it.name != "" {
		return it.name
	}
	return filepath.Base(it.path)
}

// deleteOverlays removes the installed overlay files at paths, after confirmation.
//   - notFound are the exact names that matched nothing; they are reported as kept.
//   - A name installed in several layers is refused unless --layer chose one.
func deleteOverlays(cmd *cobra.Command, paths []string, printListing bool, notFound []string) error {
	var kept []report.Kept
	for _, term := range notFound {
		kept = append(kept, report.Kept{Overlay: report.Overlay{Name: term}, Reason: report.KeptNotFound})
	}
	items := make([]removalItem, len(paths))
	for i, path := range paths {
		items[i] = removalItem{name: image.InstalledName(path), path: path}
	}

	if !isScoped(cmd) {
		// The caller reported a directory that cannot be read.
		copies, _ := image.ScanOverlays(image.ScanOptions{})
		var ambiguous, lines []string
		for _, it := range items {
			if len(copies[it.name]) < 2 || slices.Contains(ambiguous, it.name) {
				continue
			}
			ambiguous = append(ambiguous, it.name)
			lines = append(lines, "  "+it.name+config.LayerNote(copies[it.name]...))
			kept = append(kept, report.Kept{Overlay: report.Overlay{Name: it.name}, Reason: report.KeptAmbiguous,
				Error: "installed in several layers; choose one with --layer"})
		}
		if len(ambiguous) > 0 {
			if removeJSON {
				if err := writeRemovalDoc(cmd.OutOrStdout(), removePreview, nil, kept); err != nil {
					return err
				}
			}
			return fmt.Errorf("%w:\n%s", errSeveralLayers, strings.Join(lines, "\n"))
		}
	}

	// Display grouped by directory
	byDir := make(map[string][]string)
	for _, it := range items {
		dir := filepath.Dir(it.path)
		byDir[dir] = append(byDir[dir], it.name)
	}
	if printListing && !removeJSON {
		firstDir := true
		for _, dir := range config.GetImageSearchPaths() {
			dirNames := byDir[dir]
			if len(dirNames) == 0 {
				continue
			}
			if !firstDir {
				fmt.Println()
			}
			firstDir = false
			fmt.Println(dirHeader(dir))
			for _, name := range dirNames {
				fmt.Printf("  %s\n", name)
			}
		}
	}

	if !confirmOverlayRemoval(cmd, len(items), "overlay") {
		return nil
	}
	return removeItems(cmd, items, kept)
}

// confirmOverlayRemoval asks before a removal, on stderr so the prompt never reaches
// a document on stdout. A preview and -y do not ask. It reports whether to go on.
func confirmOverlayRemoval(cmd *cobra.Command, n int, what string) bool {
	if removePreview || utils.ShouldAnswerYes() {
		return true
	}
	fmt.Fprint(os.Stderr, "\n")
	return utils.Confirm(cmd.Context(), os.Stderr, fmt.Sprintf("Remove %d %s? Cannot be undone. [y/N]: ", n, plural(what, n)))
}

// removeExternalOverlays removes overlay files specified by direct path.
func removeExternalOverlays(cmd *cobra.Command, paths []string) error {
	// Resolve and validate each path
	var items []removalItem
	var kept []report.Kept
	for _, p := range paths {
		abs, err := filepath.Abs(p)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(items, func(it removalItem) bool { return it.path == abs }) {
			continue
		}
		if err := utils.CheckFile(abs); err != nil {
			utils.PrintError("%s %v", displayPath(abs), err)
			entry := report.Kept{Location: report.Location{Path: abs}, Reason: report.KeptNotFound}
			if !errors.Is(err, utils.ErrFileNotFound) {
				entry.Reason, entry.Error = report.KeptFailed, err.Error()
			}
			kept = append(kept, entry)
			continue
		}
		items = append(items, removalItem{path: abs})
	}
	if len(items) == 0 {
		return finishOverlayRemoval(cmd, nil, kept)
	}

	if !removeJSON {
		fmt.Println("Overlay files to be removed:")
		for _, it := range items {
			fmt.Printf("  %s\n", it.path)
		}
	}
	if !confirmOverlayRemoval(cmd, len(items), "overlay file") {
		return nil
	}
	return removeItems(cmd, items, kept)
}

// removeItems removes each item, or in a preview only checks that it could be.
// What cannot be removed is kept, with the reason.
func removeItems(cmd *cobra.Command, items []removalItem, kept []report.Kept) error {
	var removed []report.Removed
	for _, it := range items {
		rec := removalRecord(it)
		reason, err := removeOne(it, removePreview)
		switch reason {
		case "":
			removed = append(removed, report.Removed{Overlay: rec.Overlay, Location: rec.Location})
			if !removePreview && !removeJSON {
				utils.PrintSuccess("Removed %s%s.", it.label(), config.LayerNote(it.path))
			}
			continue
		}
		if !removeJSON {
			utils.PrintError("Cannot remove %s%s: %s", it.label(), config.LayerNote(it.path), keptReason(it.path, err))
		}
		rec.Reason, rec.Error = reason, err.Error()
		kept = append(kept, rec)
	}
	return finishOverlayRemoval(cmd, removed, kept)
}

// keptReason is err for a message that names the overlay already: a leading path becomes "it".
func keptReason(path string, err error) string {
	if rest, ok := strings.CutPrefix(err.Error(), path+" "); ok {
		return "it " + rest
	}
	return utils.WithoutPath(err).Error()
}

// removeOne removes one overlay file and its .env sidecar, or with preview only
// checks that it could be: the directory and the file are writable and no process
// holds the file. It returns why it was kept, or "" when it was removed.
func removeOne(it removalItem, preview bool) (string, error) {
	if !utils.CanWriteToDir(filepath.Dir(it.path)) {
		return report.KeptProtected, errFolderReadOnly
	}
	lock, err := image.AcquireLock(it.path, true)
	switch {
	case errors.Is(err, image.ErrInUse):
		return report.KeptInUse, err
	case errors.Is(err, image.ErrProtected):
		return report.KeptProtected, err
	case err != nil:
		return report.KeptFailed, err
	}
	lock.Close()
	if preview {
		return "", nil
	}
	if err := os.Remove(it.path); err != nil {
		return report.KeptFailed, err
	}
	artifactcache.Forget(it.path)
	envPath := it.path + ".env"
	if utils.FileExists(envPath) {
		if err := os.Remove(envPath); err != nil {
			utils.PrintDebug("Failed to remove env file %s: %v", envPath, err)
		}
	}
	return "", nil
}

// removalRecord describes an item before it is touched: its name, type and
// architecture from the image, and where it is.
func removalRecord(it removalItem) report.Kept {
	rec := report.Kept{Overlay: report.Overlay{Name: it.name}, Location: plannedLocation(it.path, true)}
	if rt, err := meta.ReadRuntime(it.path); err == nil {
		rec.Type, rec.Arch = rt.Type, rt.Platform.Arch
		if rec.Name == "" {
			rec.Name = rt.Name
		}
	}
	return rec
}

// finishOverlayRemoval prints the document under --json, and returns an error when an overlay that was named or selected was kept.
func finishOverlayRemoval(cmd *cobra.Command, removed []report.Removed, kept []report.Kept) error {
	if removeJSON {
		if err := writeRemovalDoc(cmd.OutOrStdout(), removePreview, removed, kept); err != nil {
			return err
		}
	}
	if n := len(kept); n > 0 {
		return fmt.Errorf("%d %s not removed", n, plural("overlay", n))
	}
	return nil
}

// writeRemovalDoc prints what a removal took, or in a preview would take, and
// what it left.
func writeRemovalDoc(w io.Writer, preview bool, removed []report.Removed, kept []report.Kept) error {
	if preview {
		return report.Write(w, &report.RemovalPlan{WouldRemove: removed, Kept: kept})
	}
	return report.Write(w, &report.Removal{Removed: removed, Kept: kept})
}
