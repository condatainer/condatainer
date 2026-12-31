package lsf

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/condatainer/condatainer/internal/scheduler/command"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/utils"
)

// lsfClient is the Client of IBM Spectrum LSF.
// EXPERIMENTAL: LSF is tested on a small test cluster only and may have edge cases. Feedback welcome.
type lsfClient struct {
	bsubBin           string
	bjobsBin          string
	lshostsBin        string
	bhostsBin         string
	bmgroupBin        string
	bqueuesBin        string
	bparamsBin        string
	jobIDRe           *regexp.Regexp
	cachedClusterInfo *model.ClusterInfo
}

// newLsfClient runs LSF through its commands, from the absolute path of bsub.
func newLsfClient(binPath string) *lsfClient {
	bjobsCmd := command.Sibling(binPath, "bjobs")

	return &lsfClient{
		bsubBin:    binPath,
		bjobsBin:   bjobsCmd,
		lshostsBin: command.Sibling(binPath, "lshosts"),
		bhostsBin:  command.Sibling(binPath, "bhosts"),
		bmgroupBin: command.Sibling(binPath, "bmgroup"),
		bqueuesBin: command.Sibling(binPath, "bqueues"),
		bparamsBin: command.Sibling(binPath, "bparams"),
		jobIDRe:    regexp.MustCompile(`Job <(\d+)> is submitted`),
	}
}

func (l *lsfClient) Kind() *model.Kind { return Kind }

func (l *lsfClient) Bin() string { return l.bsubBin }

// Version returns the LSF version string, or "" on failure.
func (l *lsfClient) Version(ctx context.Context) string {
	version, err := l.getLsfVersion(ctx)
	if err != nil {
		return ""
	}
	return version
}

// getLsfVersion attempts to get the LSF version
func (l *lsfClient) getLsfVersion(ctx context.Context) (string, error) {
	output, err := command.Run(ctx, "LSF", "get-version", l.bsubBin, "-V")
	if err != nil {
		return "", err
	}

	return parseLsfVersion(string(output)), nil
}

var lsfVersionRe = regexp.MustCompile(`LSF\D*(\d+(?:\.\d+)+)`)

// parseLsfVersion reads the version from "IBM Spectrum LSF 10.1.0.0 build 602464, May 13 2025". Else it is the first line.
func parseLsfVersion(out string) string {
	if m := lsfVersionRe.FindStringSubmatch(out); m != nil {
		return m[1]
	}
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	return line
}

// buildLsfDepCondition returns the condition expression for bsub -w, or "" if deps is empty.
// Format: done(ID1) && exit(ID2) && ended(ID3)
// afterok→done(), afternotok→exit(), afterany→ended()
func buildLsfDepCondition(deps []model.Dependency) string {
	var conditions []string
	for _, dep := range deps {
		var lsfFn string
		switch dep.Type {
		case model.DependencyAfterNotOK:
			lsfFn = "exit"
		case model.DependencyAfterAny:
			lsfFn = "ended"
		default: // DependencyAfterOK and any unknown type
			lsfFn = "done"
		}
		for _, id := range dep.JobIDs {
			conditions = append(conditions, fmt.Sprintf("%s(%s)", lsfFn, id))
		}
	}
	return strings.Join(conditions, " && ")
}

// buildLsfArgs returns the bsub arguments derived from deps (not including "< scriptPath").
func buildLsfArgs(deps []model.Dependency) []string {
	var args []string
	if cond := buildLsfDepCondition(deps); cond != "" {
		args = append(args, "-w", cond, "-ti")
	}
	return args
}

var lsfIDRe = regexp.MustCompile(`^([0-9]+)(\[[0-9]+\])?$`)

// parseLsfJobID reads the ID of a job or an array, "123", or of a task, "123[4]".
func parseLsfJobID(text string) (model.JobID, bool) {
	m := lsfIDRe.FindStringSubmatch(text)
	switch {
	case m == nil:
		return model.JobID{}, false
	case m[2] != "":
		return model.JobID{Job: m[1], Task: text}, true
	}
	return model.JobID{Job: m[1]}, true
}

// lsfUsualRe matches the line that bsub prints for every job.
var lsfUsualRe = regexp.MustCompile(`^Job <\d+> is submitted to .*queue <[^>]*>\.$`)

func (l *lsfClient) Submit(ctx context.Context, scriptPath string, deps []model.Dependency) (model.JobID, error) {
	if err := Kind.CheckDependencies(deps); err != nil {
		return model.JobID{}, err
	}
	// LSF reads the script from stdin, so bsub runs under a shell: bsub < script.lsf
	words := append([]string{l.bsubBin}, buildLsfArgs(deps)...)
	shellCmd := utils.ShellWords(words) + " < " + utils.ShellWord(scriptPath)
	// With BSUB_QUIET in the user's shell bsub does not print the ID.
	output, err := command.RunEnv(ctx, command.EnvWithout("BSUB_QUIET"), "LSF", "submit", "bash", "-c", shellCmd)
	if err != nil {
		return model.JobID{}, model.NewSubmissionError("LSF", filepath.Base(scriptPath), string(output), err)
	}

	// Parse job ID from output like "Job <12345> is submitted to queue <normal>."
	matches := l.jobIDRe.FindStringSubmatch(string(output))
	if len(matches) < 2 {
		return model.JobID{}, model.JobIDUnknown(output)
	}
	command.ShowSiteText(ctx, output, lsfUsualRe)

	return model.JobID{Job: matches[1]}, nil
}

// parseLsfHostMemoryMB reads an lshosts memory figure such as "31.9G", "65536M" or "262144".
//   - A bare number is KB, the lshosts default. LSF_UNIT_FOR_LIMITS overrides it when set.
//   - "-" means the host did not report it.
func parseLsfHostMemoryMB(memStr string) (int64, error) {
	memStr = strings.ToUpper(strings.TrimSpace(memStr))
	if memStr == "" || memStr == "-" {
		return 0, fmt.Errorf("no memory info")
	}
	digits := strings.TrimRight(memStr, "BKMGTPE")
	value, err := strconv.ParseFloat(digits, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: %s", model.ErrInvalidMemoryFormat, memStr)
	}
	unit := strings.TrimSuffix(strings.TrimPrefix(memStr, digits), "B")
	if unit == "" {
		unit = strings.TrimSuffix(strings.ToUpper(lsfConf("LSF_UNIT_FOR_LIMITS")), "B")
	}
	if unit == "" {
		unit = "K"
	}
	factor := map[string]float64{"K": 1.0 / 1024, "M": 1, "G": 1024, "T": 1024 * 1024}[unit]
	if factor == 0 {
		return 0, fmt.Errorf("%w: %s", model.ErrInvalidMemoryFormat, memStr)
	}
	return int64(value * factor), nil
}
