package container

import (
	"fmt"
	"strings"

	"github.com/condatainer/condatainer/internal/conda"
	"github.com/condatainer/condatainer/internal/utils"
	"github.com/condatainer/condatainer/internal/utils/choice"
)

// ActivationMode selects which activate.d scripts ActivationScript sources.
type ActivationMode string

const (
	// ActivationAll sources every mounted app overlay's own activate.d plus
	// the mounted conda environment's.
	ActivationAll ActivationMode = "all"
	// ActivationEnv sources only the mounted conda environment's activate.d,
	// skipping every app overlay's own.
	ActivationEnv ActivationMode = "env"
	// ActivationNone sources neither.
	ActivationNone ActivationMode = "none"
)

// ActivationModes are the values --activation takes.
var ActivationModes = choice.Of(ActivationAll, ActivationEnv, ActivationNone)

// ActivationScript returns a bash preamble sourcing activate.d scripts for mode, or ""
// when there is nothing to source, so a caller can skip wrapping the command.
//
//   - ActivationAll sources every ContributesBin() overlay (each app and the mounted
//     conda environment), deduplicated by Prefix, so a writable .img and its paired
//     snapshot are sourced once.
//   - ActivationEnv sources only /cnt_env.
//   - ActivationNone sources nothing.
func ActivationScript(overlays []string, envMounted bool, mode ActivationMode) string {
	var b strings.Builder
	switch mode {
	case ActivationAll:
		seen := map[string]bool{}
		for _, ov := range overlays {
			contribution, _ := resolveImage(cleanOverlayPath(ov))
			if !contribution.ContributesBin() || seen[contribution.Prefix] {
				continue
			}
			seen[contribution.Prefix] = true
			b.WriteString(ActivateBlock(contribution.Prefix))
		}
	case ActivationEnv:
		if envMounted {
			b.WriteString(ActivateBlock(EnvPrefix))
		}
	}
	return b.String()
}

// MMHelperScript returns a bash snippet defining and exporting the mm shell function, or "" when no environment is mounted.
//   - The function is the one `condatainer env hook` prints, without its completion.
//   - The shell is bash: export -f survives exec into bash, not into zsh or fish.
func MMHelperScript(envMounted bool) string {
	if !envMounted {
		return ""
	}
	return conda.MMFunction(conda.ShellBash) + "export -f mm\n"
}

// ActivateBlock returns bash sourcing the activate.d scripts of one prefix, each with CONDA_PREFIX set to it.
func ActivateBlock(prefix string) string {
	var b strings.Builder
	q := utils.ShellQuote(prefix)
	fmt.Fprintf(&b, "if [ -d %s/etc/conda/activate.d ]; then\n", q)
	fmt.Fprintf(&b, "  for __cnt_f in %s/etc/conda/activate.d/*.sh; do\n", q)
	b.WriteString("    [ -e \"$__cnt_f\" ] || continue\n")
	fmt.Fprintf(&b, "    CONDA_PREFIX=%s . \"$__cnt_f\"\n", q)
	b.WriteString("  done\n")
	b.WriteString("fi\n")
	return b.String()
}
