package jobscript

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// ExportPrefix names the copy of each resource variable that CondaTainer reads back.
// A user's own NCPU or MEM cannot shadow it.
const ExportPrefix = "CNT_"

// ExportJobIDVar names the variable that records which job the exports describe.
const ExportJobIDVar = ExportPrefix + "JOB_ID"

// LoginNodeVar names the variable that records the login node a job was submitted from.
const LoginNodeVar = ExportPrefix + "LOGIN_NODE"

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

// resourceVar is one normalized resource variable.
type resourceVar struct{ name, value string }

// ResourceEnvVars returns the KEY=VALUE resource variables derived from rs.
//   - Scripts read the short names. CurrentJobResources reads the CNT_ copies.
//   - Always set: NNODE, NRANK and NCPU (the CPUs of one rank), each as CNT_<name> too.
//   - OMP_NUM_THREADS is not one of them. Only a run sets it, when it is unset (RunEnvVars).
//   - NRANK_PER_NODE only when RanksPerNode is known.
//   - MEM (MB per rank) and MEM_GB when memory is specified.
//   - Parsing rounds RanksPerNode up when Nodes and Ranks do not divide evenly. The script then enforces the layout memory assumed.
func ResourceEnvVars(rs *model.ResourceSpec) []string {
	nodes := 1
	cpusPerTask := 1
	var ranksPerNode int // 0 = unknown / free-distribution
	var directNtasks int // rs.Ranks when explicitly set

	if rs != nil {
		if rs.Nodes > 0 {
			nodes = rs.Nodes
		}
		if rs.RanksPerNode > 0 {
			ranksPerNode = rs.RanksPerNode
		}
		if rs.CpusPerRank > 0 {
			cpusPerTask = rs.CpusPerRank
		}
		directNtasks = rs.Ranks
	}

	// Total rank count: prefer the directly set Ranks; fall back to topology derivation.
	ranks := directNtasks
	if ranks <= 0 {
		t := ranksPerNode
		if t <= 0 {
			t = 1
		}
		ranks = nodes * t
	}

	vars := []resourceVar{
		{"NNODE", strconv.Itoa(nodes)},
		{"NRANK", strconv.Itoa(ranks)},
		{"NCPU", strconv.Itoa(cpusPerTask)},
	}
	if ranksPerNode > 0 {
		vars = append(vars, resourceVar{"NRANK_PER_NODE", strconv.Itoa(ranksPerNode)})
	}
	if rs != nil {
		if memPerRankMB := rs.GetMemPerRankMB(); memPerRankMB > 0 {
			vars = append(vars,
				resourceVar{"MEM", strconv.FormatInt(memPerRankMB, 10)},
				resourceVar{"MEM_GB", strconv.FormatInt(memPerRankMB/1024, 10)})
		}
	}

	env := make([]string, 0, 2*len(vars)+1)
	for _, v := range vars {
		env = append(env, v.name+"="+v.value, ExportPrefix+v.name+"="+v.value)
	}
	return env
}

// writeResourceExports writes the resource variables of rs as export lines.
//   - Every scheduler's job script calls it, so a job shows the same variables whichever scheduler runs it.
//   - One unset line comes first, so a variable the job inherited from its submitter and rs leaves out does not survive.
//   - jobVar is the scheduler's variable that is set in every job. Its value is recorded beside them.
func writeResourceExports(w io.Writer, rs *model.ResourceSpec, jobVar string) {
	names := make([]string, 0, 2*len(jobenv.Resources))
	for _, name := range jobenv.Resources {
		names = append(names, name, ExportPrefix+name)
	}
	fmt.Fprintf(w, "unset %s\n", strings.Join(names, " "))
	for _, kv := range ResourceEnvVars(rs) {
		fmt.Fprintf(w, "export %s\n", kv)
	}
	fmt.Fprintf(w, "export %s=\"$%s\"\n\n", ExportJobIDVar, jobVar)
}
