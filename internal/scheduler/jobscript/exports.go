package jobscript

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// LoginNodeVar names the variable that records the login node a job was submitted from.
const LoginNodeVar = "CNT_LOGIN_NODE"

// LoginNode returns the login node a job is tied to, or "" when none is known.
//   - A recorded value that is a plain host name wins, so a chain of jobs keeps the first login node.
//   - Outside a job it is this node's name.
//   - Inside a job with none recorded it is "", since a compute node is not a login node.
func LoginNode() string {
	if node := os.Getenv(LoginNodeVar); model.ValidateNodeName(node) == nil {
		return node
	}
	if jobenv.IsInsideJob() {
		return ""
	}
	if node, err := os.Hostname(); err == nil && model.ValidateNodeName(node) == nil {
		return node
	}
	return ""
}

// writeLoginNodeExport writes the login node as an export line, when one is known.
//   - Every scheduler's job script calls it, with or without a resource spec.
func writeLoginNodeExport(w io.Writer) {
	if node := LoginNode(); node != "" {
		fmt.Fprintf(w, "export %s=%s\n\n", LoginNodeVar, node)
	}
}

// ResourceEnvVars returns the size of one rank of rs as KEY=VALUE variables, which scripts and recipes read.
//   - NCPU is always set. MEM (MB) and MEM_GB are set when memory is specified.
//   - OMP_NUM_THREADS is not one of them. Only a run sets it, when it is unset (RunEnvVars).
//   - A program takes its rank and the number of ranks from the variables of mpiexec.
func ResourceEnvVars(rs *model.ResourceSpec) []string {
	cpus, mem := rankSize(rs)
	env := []string{"NCPU=" + strconv.Itoa(cpus)}
	if mem > 0 {
		env = append(env, "MEM="+strconv.FormatInt(mem, 10), "MEM_GB="+strconv.FormatInt(mem/1024, 10))
	}
	return env
}

// InternalEnvVars returns the ranks of rs and the size of one as the variables CondaTainer reads back in the job. Only a job script sets them.
func InternalEnvVars(rs *model.ResourceSpec) []string {
	ranks := 1
	if rs != nil {
		ranks = rs.GetRanks()
	}
	cpus, mem := rankSize(rs)
	env := []string{jobenv.InternalRanks + "=" + strconv.Itoa(ranks), jobenv.InternalCpus + "=" + strconv.Itoa(cpus)}
	if mem > 0 {
		env = append(env, jobenv.InternalMem+"="+strconv.FormatInt(mem, 10))
	}
	return env
}

// rankSize is the CPUs of one rank, at least 1, and its memory in MB, 0 when none is specified. rs can be nil.
func rankSize(rs *model.ResourceSpec) (cpus int, memMB int64) {
	if rs == nil {
		return 1, 0
	}
	return max(rs.CpusPerRank, 1), rs.GetMemPerRankMB()
}

// writeResourceExports writes the resource variables of rs, and the internal ones, as export lines.
//   - Every scheduler's job script calls it, so a job shows the same variables whichever scheduler runs it.
//   - One unset line comes first, so a variable the job inherited from its submitter and rs leaves out does not survive.
//   - jobVar is the scheduler's variable that is set in every job. Its value is recorded beside them.
func writeResourceExports(w io.Writer, rs *model.ResourceSpec, jobVar string) {
	fmt.Fprintf(w, "unset %s\n", strings.Join(slices.Concat(jobenv.Resources, jobenv.Internal), " "))
	for _, kv := range slices.Concat(ResourceEnvVars(rs), InternalEnvVars(rs)) {
		fmt.Fprintf(w, "export %s\n", kv)
	}
	fmt.Fprintf(w, "export %s=\"$%s\"\n\n", jobenv.InternalID, jobVar)
}

// writeGivenMem writes lines that set MEM and MEM_GB from what the job was given, where that can differ from what rs says.
//   - memVar holds the memory in MB, for each CPU or for each node as rs asks for it. Without a value in it the memory is that of rs.
//   - nodeRanks is shell words with the ranks on each node, for ranks that share a node's memory. The fullest node decides, since every rank gets the same MEM.
//   - Without a number in nodeRanks all the ranks count as on one node.
//   - With neither it writes nothing.
func writeGivenMem(w io.Writer, rs *model.ResourceSpec, memVar, nodeRanks string) {
	if !rs.SharesNodeMem() {
		nodeRanks = ""
	}
	export := "export MEM_GB=$((MEM / 1024)) " + jobenv.InternalMem + "=$MEM"
	perRank := func(mem string) string {
		switch {
		case rs.CpuShareMB() > 0:
			return fmt.Sprintf("%s * %d", mem, max(rs.CpusPerRank, 1))
		case nodeRanks != "":
			return mem + " / _RANKS"
		}
		return fmt.Sprintf("%s / %d", mem, max(rs.RanksPerNode, 1))
	}
	if nodeRanks != "" {
		fmt.Fprintf(w, "_RANKS=0\nfor _n in %s; do\n", nodeRanks)
		fmt.Fprintf(w, "  if [ \"${_n%%%%(*}\" -gt $_RANKS ] 2>/dev/null; then _RANKS=${_n%%%%(*}; fi\ndone\n")
		fmt.Fprintf(w, "if [ $_RANKS = 0 ]; then _RANKS=%d; fi\n", rs.GetRanks())
		fmt.Fprintf(w, "export MEM=$((%s))\n%s\n", perRank(strconv.FormatInt(rs.MemPerNodeMB, 10)), export)
	}
	if memVar != "" {
		fmt.Fprintf(w, "if [ \"${%s:-0}\" -gt 0 ] 2>/dev/null; then\n", memVar)
		fmt.Fprintf(w, "  export MEM=$((%s))\n  %s\nfi\n", perRank(memVar), export)
	}
	if memVar != "" || nodeRanks != "" {
		fmt.Fprintln(w)
	}
}
