package scheduler

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// lsfConf is the value of a site parameter: the environment's, else the one in lsf.conf, else "".
//   - lsf.conf is in LSF_ENVDIR, or in /etc when that is not set.
func lsfConf(key string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	dir := os.Getenv("LSF_ENVDIR")
	if dir == "" {
		dir = "/etc"
	}
	data, err := os.ReadFile(filepath.Join(dir, "lsf.conf"))
	if err != nil {
		return ""
	}
	value := ""
	for _, line := range strings.Split(string(data), "\n") {
		name, rest, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && strings.TrimSpace(name) == key {
			value = strings.Trim(strings.TrimSpace(stripInlineComment(rest)), `"'`)
		}
	}
	return value
}

var lsfPerTaskRe = regexp.MustCompile(`(?m)^\s*RESOURCE_RESERVE_PER_TASK\s*=\s*[Yy]`)

// lsfPerTask is what each bparams said, by its path.
var lsfPerTask sync.Map

// lsfReservesPerTask reports whether a plain rusage[mem=X] is X for each task at this site, not X for each host.
//   - The site is asked once, with the bparams beside the submit command.
//   - It is per host, the default of LSF, when the site cannot be asked.
func lsfReservesPerTask(h Host) bool {
	if h.Bin == "" {
		return false
	}
	bin := siblingBin(h.Bin, "bparams")
	if bin == "" {
		return false
	}
	if perTask, ok := lsfPerTask.Load(bin); ok {
		return perTask.(bool)
	}
	out, err := runCommand(context.Background(), "LSF", "query-parameters", bin, "-a")
	perTask := err == nil && lsfPerTaskRe.Match(out)
	lsfPerTask.Store(bin, perTask)
	return perTask
}
