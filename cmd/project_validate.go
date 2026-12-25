package cmd

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/condatainer/condatainer/internal/image/freeze"
	"github.com/condatainer/condatainer/internal/project/lock"
	"github.com/condatainer/condatainer/internal/project/restore"
	"github.com/condatainer/condatainer/internal/report"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/spf13/cobra"
)

func newProjectValidateCmd() *cobra.Command {
	var jsonOutput, lockOnly, payload bool
	cmd := &cobra.Command{
		Use:   "validate",
		Short: "Check the lock is complete and consistent with the scripts",
		Long: `Check that the lock is complete and consistent with the scripts.

- Every declaration in the scripts has a pin.
- Every pin is declared by a script, or is manual.
- Every pin has a recorded overlay for each architecture its recipe builds.
- Every recorded overlay matches its keys, and its dependencies are recorded.
- Every pin is installed on this machine, and no project file was changed.

--payload needs squashfuse and apptainer.`,
		Example: `  condatainer project validate  # Lock, scripts and installed overlays
  condatainer project validate --lock-only`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			root, err := projectRoot(!jsonOutput)
			if err != nil {
				return err
			}
			current, err := lock.Load(root)
			if err != nil {
				return err
			}
			scanned, err := lock.Scan(root, lock.ScanOptions{})
			if err != nil {
				return err
			}
			verified, problems := verifyLock(root, current)
			needPin := requestsNeedingPin(current, verified, scanned)

			// An installed check is only meaningful over a lock that verifies.
			var notInstalled []string
			if !lockOnly && len(problems) == 0 {
				notInstalled = installedProblems(cmd.Context(), root, current, verified, payload)
			}

			total := len(problems) + len(scanned.Findings) + len(needPin) + len(notInstalled) + len(lock.StalePins(current, scanned))
			if missingBaseProblem(current) != "" {
				total++
			}
			if jsonOutput {
				if err := writeValidation(cmd, root, current, problems, needPin, scanned, notInstalled); err != nil {
					return err
				}
				// The exit status is the answer; the format only changes how it
				// is explained.
				if total > 0 {
					return fmt.Errorf("project is not valid: %s", utils.Count(total, "problem"))
				}
				return nil
			}
			headers, others := splitFindings(scanned.Findings)
			rest := *scanned
			rest.Findings = others
			for _, problem := range projectProblems(current, verified, &rest, problems) {
				utils.PrintError("%s", problem)
			}
			printHeaderErrors(utils.PrintError, headers)
			for _, problem := range notInstalled {
				utils.PrintError("%s", problem)
			}
			printSymlinks(scanned.SymlinkedScripts, scanned.SymlinkedDirs)
			if total > 0 {
				return fmt.Errorf("project is not valid: %s", utils.Count(total, "problem"))
			}
			counts := utils.Count(len(current.Pins), "pin") + ", " + utils.Count(len(scanned.Scripts), "script")
			if lockOnly {
				utils.PrintSuccess("Lock is valid: %s. Installed overlays were not checked.", counts)
			} else {
				utils.PrintSuccess("Project is valid: %s", counts)
			}
			return nil
		},
	}
	jsonFlag(cmd.Flags(), &jsonOutput)
	cmd.Flags().BoolVar(&lockOnly, "lock-only", false, "Check the lock and scripts only; no installed overlays needed (for CI)")
	cmd.Flags().BoolVar(&payload, "payload", false,
		"Also check installed file contents (reads the whole overlays)")
	cmd.MarkFlagsMutuallyExclusive("lock-only", "payload")
	return cmd
}

// installedProblems reports each pin that is not installed here, as an artifact
// that agrees with the lock under its match mode, and with payload each installed one
// whose files do not match its recorded payload key. A pin is one problem.
//   - A build dependency is one only when it cannot be restored.
func installedProblems(ctx context.Context, root string, l *lock.Lock, verified *lock.Verified, payload bool) []string {
	plan := restore.Compute(root, l, restore.Options{Verified: verified})
	problems := slices.Clone(plan.Problems)
	for _, step := range plan.Steps {
		label := step.Name
		if step.Destination != "" {
			label = lock.PathPrefix + step.Destination
		}
		why := strings.Join(step.Problems, "; ")
		if !step.Direct {
			if why != "" {
				problems = append(problems, label+": "+why)
			}
			continue
		}
		if step.Replaces != "" {
			problems = append(problems, label+" differs from its pin")
			continue
		}
		if step.Action != restore.ActionAdopt {
			line := label + " is not installed here"
			switch {
			case why != "":
				line += ": " + why
			case step.Cause != "":
			case step.Action == restore.ActionFetch:
				line += " (restore would pull it)"
			default:
				line += fmt.Sprintf(" (restore would %s it)", step.Action)
			}
			problems = append(problems, line)
			continue
		}
		if !payload || step.Path == "" {
			continue
		}
		if err := freeze.VerifyPayload(ctx, step.Path); err != nil && !errors.Is(err, freeze.ErrNoPayloadKey) {
			problems = append(problems, fmt.Sprintf("%s: %v", label, err))
		}
	}
	return problems
}

func writeValidation(cmd *cobra.Command, root string, l *lock.Lock, problems []lock.Problem, needPin []lock.Request, scanned *lock.ScanResult, notInstalled []string) error {
	return report.Write(cmd.OutOrStdout(), validationDoc(root, l, problems, needPin, scanned, notInstalled))
}

// validationDoc is the verdict of `project validate`.
// A problem of the lock names its pin, else its artifact; the installed problems are plain messages.
func validationDoc(root string, l *lock.Lock, problems []lock.Problem, needPin []lock.Request, scanned *lock.ScanResult, notInstalled []string) *report.ProjectValidation {
	doc := &report.ProjectValidation{Root: root, Scripts: report.List[string](scanned.Scripts),
		Findings: findings(scanned.Findings), Unpinned: report.List[report.Declaration]{},
		SymlinkedScripts: scanned.SymlinkedScripts, SymlinkedDirs: scanned.SymlinkedDirs,
		Problems: report.List[report.Problem]{}}
	if doc.Scripts == nil {
		doc.Scripts = report.List[string]{}
	}
	for _, p := range problems {
		name := p.Request
		if name == "" {
			name = p.Artifact
		}
		doc.Problems = append(doc.Problems, report.Problem{Name: name, Message: p.Reason})
	}
	if reason := missingBaseProblem(l); reason != "" {
		doc.Problems = append(doc.Problems, report.Problem{Message: reason})
	}
	doc.Problems = append(doc.Problems, problemList(notInstalled)...)
	for _, key := range lock.StalePins(l, scanned) {
		doc.Problems = append(doc.Problems, report.Problem{Name: key, Message: stalePinProblem(key)})
	}
	for _, request := range needPin {
		doc.Unpinned = append(doc.Unpinned, declaration(request, "", true))
	}
	doc.Valid = len(doc.Problems) == 0 && len(doc.Findings) == 0 && len(doc.Unpinned) == 0
	return doc
}
