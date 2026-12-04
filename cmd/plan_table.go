package cmd

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/condatainer/condatainer/internal/build"
	"github.com/condatainer/condatainer/internal/utils"
)

// planRow is one overlay of a plan block.
type planRow struct {
	name, action string
	notes        []string
}

// planTable aligns the rows in columns: name, action, notes. The name column is at least nameW wide.
//   - A row with no action is its name alone.
func planTable(rows []planRow, nameW int) []string {
	actionW := 0
	for _, r := range rows {
		nameW = max(nameW, len(r.name))
		if len(r.notes) > 0 {
			actionW = max(actionW, len(r.action))
		}
	}
	lines := make([]string, 0, len(rows))
	for _, r := range rows {
		line := "  " + r.name
		switch {
		case r.action == "" && len(r.notes) == 0:
		case len(r.notes) == 0:
			line += strings.Repeat(" ", 3+nameW-len(r.name)) + r.action
		default:
			line += strings.Repeat(" ", 3+nameW-len(r.name)) + r.action +
				strings.Repeat(" ", 4+actionW-len(r.action)) + utils.StyleDim(strings.Join(r.notes, "  "))
		}
		lines = append(lines, line)
	}
	return lines
}

// planAction is what is done to one overlay: pulled from a registry host, or built here or by a job, and rebuilt when it replaces an installed one.
func planAction(s build.PlannedStep, rebuild bool) string {
	if s.Pull {
		host, _, _ := strings.Cut(s.Endpoint, "/")
		return "pull from " + host
	}
	verb := "build"
	if rebuild {
		verb = "rebuild"
	}
	if s.InJob {
		return verb + " by job"
	}
	return verb + " locally"
}

// planPath is path relative to the working directory when it lies under it, else absolute.
// A file directly in the working directory starts with ./ so it reads as a path, not a name.
func planPath(path string) string {
	wd, err := os.Getwd()
	if err != nil {
		return path
	}
	rel, err := filepath.Rel(wd, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return path
	}
	if !strings.Contains(rel, string(filepath.Separator)) {
		return "." + string(filepath.Separator) + rel
	}
	return rel
}
