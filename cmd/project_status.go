package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/condatainer/condatainer/internal/project"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

func newProjectStatusCmd() *cobra.Command {
	var jsonOutput, helpers, scripts bool
	cmd := &cobra.Command{
		Use:   "status [flags] [path]",
		Short: "Show project state and which scripts are locked",
		Long: `Show the project the current directory is in, or the one --project names.

- Number of pinned overlays, and the overlays that have no pin yet.
- Pins no script declares, and header errors in the scripts.
- Project files that differ from their pins.
- Number of overlays helpers used that are not pinned.

With a path, show how many scripts in each folder under it are locked.

- A script is locked when every overlay it names is pinned.
- Scripts that name no overlay are not counted.
- Ignored scripts are not counted. ` + "`project ignore --list`" + ` shows them.`,
		Example: `  condatainer project status
  condatainer project status .               # Each folder here
  condatainer project status src/ --scripts  # Each script under src/
  condatainer project status src/run.sh      # One script
  condatainer project status --helpers       # Overlays helpers used here`,
		Args:         cobra.MaximumNArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if helpers && len(args) > 0 {
				return errors.New("--helpers takes no path")
			}
			if scripts && len(args) == 0 {
				args = []string{"."}
			}
			if len(args) > 0 {
				return runScriptStatus(cmd.OutOrStdout(), args[0], scripts, jsonOutput)
			}
			root, err := projectRoot(false)
			if errors.Is(err, lock.ErrNoProject) {
				return printNoProjectStatus(jsonOutput)
			}
			if err != nil {
				return err
			}
			status, err := project.StatusAt(root)
			if err != nil {
				return err
			}
			if jsonOutput {
				return printJSON(status)
			}
			utils.PrintMessage("Project: %s", status.Root)
			if helpers {
				return writeHelperOverlays(cmd.OutOrStdout(), status.HelperOverlays)
			}
			pins := utils.Count(status.PinCount, "pin")
			if !status.NoBase && len(status.Problems)+len(status.Unpinned)+len(status.StalePins)+len(status.Findings)+len(status.ChangedFiles) == 0 {
				pins += ". Every dependency is pinned."
			}
			utils.PrintMessage("%s", pins)
			if status.NoBase {
				utils.PrintWarning("%s", noBase)
			}
			for _, problem := range status.Problems {
				utils.PrintWarning("%s", problem)
			}
			for _, problem := range status.UnreadGitignores {
				warnUnreadGitignore(errors.New(problem))
			}
			if len(status.Unpinned) > 0 {
				utils.PrintWarning("%s not pinned:", utils.Count(len(status.Unpinned), "dependency"))
				for _, key := range status.Unpinned {
					utils.PrintMessage("  %s", key)
				}
			}
			if len(status.StalePins) > 0 {
				utils.PrintWarning("%s no script declares:", utils.Count(len(status.StalePins), "pin"))
				for _, key := range status.StalePins {
					utils.PrintMessage("  %s", key)
				}
			}
			printScanFindings(status.Findings)
			printChangedFiles(status.Root, status.ChangedFiles)
			printUnpinnedHelperCount(status.HelperOverlays)
			printSymlinks(status.SymlinkedScripts, status.SymlinkedDirs)
			return nil
		},
	}
	cmd.Flags().BoolVar(&helpers, "helpers", false, "List the overlays helpers used here, and which are pinned")
	cmd.Flags().BoolVar(&scripts, "scripts", false, "List each script under the path (default: the current directory)")
	cmd.MarkFlagsMutuallyExclusive("helpers", "scripts")
	jsonFlag(cmd.Flags(), &jsonOutput)
	return cmd
}

// scriptStatusReport is what `project status <path> --json` writes.
type scriptStatusReport struct {
	Root string `json:"root"`
	// Path is the path asked about, relative to the root.
	Path string `json:"path"`
	// LeftOut is set when the lock does not read the path at all.
	LeftOut *lock.LeftOut       `json:"left_out,omitempty"`
	Scripts []lock.ScriptStatus `json:"scripts"`
}

// runScriptStatus shows which scripts at or under a path are locked: a row for each folder, or for each script with list or when the path is a file.
//   - Paths are shown as arg writes them, so a row can be given back to the command.
func runScriptStatus(out io.Writer, arg string, list, jsonOutput bool) error {
	root, err := projectRoot(false)
	if err != nil {
		return err
	}
	info, err := os.Stat(arg)
	if err != nil {
		return err
	}
	rel, ok := lock.ScriptPath(root, arg)
	if !ok {
		return fmt.Errorf("%s is outside the project at %s", arg, root)
	}
	shown := filepath.ToSlash(filepath.Clean(arg))
	if info.IsDir() {
		shown = strings.TrimSuffix(shown, "/") + "/"
	}
	result := scriptStatusReport{Root: root, Path: rel, Scripts: []lock.ScriptStatus{}}
	if result.LeftOut, err = lock.WhyLeftOut(root, rel, info.IsDir(), func(error) {}); err != nil {
		return err
	}
	if result.LeftOut == nil {
		if result.Scripts, err = scriptsUnder(root, rel); err != nil {
			return err
		}
	}
	switch {
	case jsonOutput:
		return printJSON(result)
	case result.LeftOut != nil:
		utils.PrintMessage("%s", leftOutLine(shown, result.LeftOut))
		return nil
	case len(result.Scripts) == 0 && info.IsDir():
		utils.PrintMessage("No script in %s names an overlay.", shown)
		return nil
	case len(result.Scripts) == 0:
		utils.PrintMessage("%s names no overlay.", shown)
		return nil
	}
	// below is a script's path from the folder asked about, or "" for the file asked about.
	below := func(script string) string {
		if rel == "." {
			return script
		}
		return strings.TrimPrefix(strings.TrimPrefix(script, rel), "/")
	}
	prefix := strings.TrimPrefix(shown, "./")
	if list || !info.IsDir() {
		return writeScriptRows(out, result.Scripts, func(script string) string { return prefix + below(script) })
	}
	return writeFolderRows(out, result.Scripts, func(script string) string {
		if folder, _, nested := strings.Cut(below(script), "/"); nested {
			return prefix + folder + "/"
		}
		return shown
	}, shown)
}

// scriptsUnder is the state of the scripts at or under the slash-separated path rel.
func scriptsUnder(root, rel string) ([]lock.ScriptStatus, error) {
	l, err := lock.Load(root)
	if err != nil {
		return nil, err
	}
	scanned, err := lock.Scan(root, lock.ScanOptions{Unread: warnUnreadGitignore})
	if err != nil {
		return nil, err
	}
	verified, _ := lock.Verify(root, l)
	return slices.DeleteFunc(lock.ScriptStatuses(l, verified, scanned), func(s lock.ScriptStatus) bool {
		return rel != "." && s.Script != rel && !strings.HasPrefix(s.Script, rel+"/")
	}), nil
}

// leftOutLine says why the lock does not read a path.
func leftOutLine(shown string, why *lock.LeftOut) string {
	switch why.By {
	case "":
		return fmt.Sprintf("%s is not locked: %s", shown, why.Reason)
	case lock.DirName + "/" + lock.IgnoreFileName:
		return fmt.Sprintf("%s is ignored by project ignore: %s", shown, strings.TrimPrefix(why.Reason, "/"))
	}
	return fmt.Sprintf("%s is ignored by %s: %s", shown, why.By, why.Reason)
}

// writeScriptRows writes a row for each script, with the reasons it is not locked.
func writeScriptRows(out io.Writer, scripts []lock.ScriptStatus, name func(string) string) error {
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SCRIPT\tSTATUS")
	for _, s := range scripts {
		state := "locked"
		if !s.Locked {
			state = utils.StyleWarning(strings.Join(s.Problems, "; "))
		}
		fmt.Fprintf(tw, "%s\t%s\n", name(s.Script), state)
	}
	return tw.Flush()
}

// writeFolderRows writes a row for each folder, with how many of its scripts are locked. The row named first comes first.
func writeFolderRows(out io.Writer, scripts []lock.ScriptStatus, folder func(string) string, first string) error {
	total, locked := map[string]int{}, map[string]int{}
	for _, s := range scripts {
		at := folder(s.Script)
		total[at]++
		if s.Locked {
			locked[at]++
		}
	}
	names := slices.Sorted(maps.Keys(total))
	if i := slices.Index(names, first); i > 0 {
		names = slices.Insert(slices.Delete(names, i, i+1), 0, first)
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "FOLDER\tSCRIPTS\tLOCKED")
	for _, name := range names {
		count := strconv.Itoa(locked[name])
		if locked[name] < total[name] {
			count = utils.StyleWarning(count)
		}
		fmt.Fprintf(tw, "%s\t%d\t%s\n", name, total[name], count)
	}
	return tw.Flush()
}

// writeHelperOverlays writes the table of the overlays helpers used.
func writeHelperOverlays(out io.Writer, overlays []project.HelperOverlay) error {
	if len(overlays) == 0 {
		utils.PrintMessage("No helper has used an overlay here that can be pinned.")
		return nil
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "OVERLAY\tUSED BY\tPINNED")
	for _, o := range overlays {
		pinned := "no"
		switch {
		case o.Pinned:
			pinned = "yes"
		case o.Writable:
			pinned = "no, freeze it first"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", strings.TrimPrefix(o.Overlay, lock.PathPrefix), strings.Join(o.Helpers, ", "), pinned)
	}
	return tw.Flush()
}

// printUnpinnedHelperCount prints how many overlays helpers used that are not pinned, or nothing when all are.
func printUnpinnedHelperCount(overlays []project.HelperOverlay) {
	n := 0
	for _, o := range overlays {
		if !o.Pinned {
			n++
		}
	}
	switch n {
	case 0:
	case 1:
		utils.PrintMessage("1 overlay used by helpers is not pinned (--helpers lists it).")
	default:
		utils.PrintMessage("%d overlays used by helpers are not pinned (--helpers lists them).", n)
	}
}

// printNoProjectStatus reports "no project" for `project status`, in
// whichever format was asked for.
//   - With no --project, nothing is at or above the current directory. A named directory is not searched above, so a project there is pointed out.
func printNoProjectStatus(jsonOutput bool) error {
	if jsonOutput {
		return printJSON(&project.ProjectStatus{})
	}
	if projectDir == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		utils.PrintMessage("No project at or above %s.", cwd)
		utils.PrintHint("Run `condatainer project init` to create one.")
		return nil
	}
	dir, err := filepath.Abs(projectDir)
	if err != nil {
		return err
	}
	utils.PrintMessage("No project at %s.", dir)
	if above, err := lock.RootAbove(dir); err == nil {
		utils.PrintMessage("It is inside the project at %s.", above)
		return nil
	}
	utils.PrintHint("Run `condatainer project init %s` to create one.", dir)
	return nil
}

func printJSON(value any) error {
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}
