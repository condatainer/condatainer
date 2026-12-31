// Package htcondor is the HTCondor scheduler.
package htcondor

import (
	"cmp"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// Kind is what is known of HTCondor. No dependency is listed, since a DAG cannot wait for a job that is submitted already.
var Kind = &model.Kind{
	Type:   model.SchedulerHTCondor,
	Submit: "condor_submit",
	Open:   func(bin string) model.Client { return newHTCondorClient(bin) },
	Env:    jobenv.HTCondor,

	JobID:        func() string { return cmp.Or(jobAdValue(dagJobAttr), jobAdValue("ClusterId")) },
	ParseID:      parseHTCondorJobID,
	Resources:    htcondorJobResources,
	JobIDExpr:    jobAdExpr("ClusterId"),
	NodeNameExpr: `$(sed -n 's/^Machine = "\(.*\)"/\1/p' "$_CONDOR_MACHINE_AD" 2>/dev/null)`,

	StopSignals: []string{"TERM", "INT"}, ReadScriptAtStart: true,

	Ignored: htcondorIgnored,

	Read:    parseHTCondor,
	ReadExt: ".sub",
	Script: model.ScriptParts{
		Ext: ".sh", Begin: setHostname, SubmitFile: htcondorSubmitFile, Exports: htcondorSpec,
		JobID: jobAdLabelExpr, ArrayIndex: jobAdExpr("ProcId"), ArrayLine: "$((" + jobAdExpr("ProcId") + " + 1))",
	},
}

// setHostname is the shell line that names the job's own node. The job gets HOSTNAME from the shell that submitted it, and bash keeps that.
func setHostname(*model.JobSpec) string { return "export HOSTNAME=$(uname -n)\n\n" }

// htcondorIgnored says which requests of a job HTCondor has no line for.
func htcondorIgnored(specs *model.ScriptSpecs) []string {
	var ignored []string
	if account := specs.Control.Account; account != "" {
		ignored = append(ignored, fmt.Sprintf("HTCondor jobs have no account, so %q has no effect. The partition sets the accounting_group.", account))
	}
	if specs.Spec != nil && specs.Spec.Gpu != nil && specs.Spec.Gpu.Type != "" && specs.Spec.Gpu.Type != "gpu" {
		ignored = append(ignored, fmt.Sprintf("HTCondor gets only the number of GPUs, so the type %q has no effect. A submit file can ask for one with require_gpus.", specs.Spec.Gpu.Type))
	}
	return ignored
}

// jobAdLabelExpr is the cluster and process ID, "12.0", for the job header.
var jobAdLabelExpr = jobAdExpr("ClusterId") + "." + jobAdExpr("ProcId")

// jobAdExpr is a shell expression for an integer attribute of the job ad file, $_CONDOR_JOB_AD.
func jobAdExpr(attr string) string {
	return `$(sed -n 's/^` + attr + ` = //p' "$_CONDOR_JOB_AD" 2>/dev/null)`
}

// jobAdValue reads an attribute of the job ad file, $_CONDOR_JOB_AD, or "" outside a job.
func jobAdValue(attr string) string {
	data, err := os.ReadFile(os.Getenv(jobenv.HTCondor.Job))
	if err != nil {
		return ""
	}
	prefix := attr + " = "
	for line := range strings.SplitSeq(string(data), "\n") {
		if value, ok := strings.CutPrefix(line, prefix); ok {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// jobAdInt is the first of attrs in the job ad that holds a whole number, and whether one did.
//   - An attribute that is an expression, such as a RequestMemory computed at match time, is skipped.
func jobAdInt(attrs ...string) (int64, bool) {
	for _, attr := range attrs {
		if n, err := strconv.ParseInt(jobAdValue(attr), 10, 64); err == nil && n >= 0 {
			return n, true
		}
	}
	return 0, false
}

// htcondorJobResources reads what the slot gave the job from its job ad, $_CONDOR_JOB_AD.
//   - HTCondor sets no variable with the request. The job ad holds it.
//   - CpusProvisioned and MemoryProvisioned (MiB) are what the slot gave, which may be more than requested. RequestCpus and RequestMemory are read without them.
//   - The GPUs are GpusProvisioned. HTCondor sets CUDA_VISIBLE_DEVICES=10000 in a job without GPUs, to hide them.
//   - A vanilla job is one rank on one node, so Nodes and RanksPerNode are not set.
//   - https://htcondor.readthedocs.io/en/latest/users-manual/env-of-job.html
func htcondorJobResources() *model.ResourceSpec {
	if _, ok := os.LookupEnv(jobenv.HTCondor.Job); !ok {
		return nil
	}
	res := &model.ResourceSpec{}
	if n, ok := jobAdInt("CpusProvisioned", "RequestCpus"); ok && n > 0 {
		res.CpusPerRank = int(n)
	}
	if n, ok := jobAdInt("MemoryProvisioned", "RequestMemory"); ok && n > 0 {
		res.MemPerNodeMB = n
	}
	if n, ok := jobAdInt("GpusProvisioned", "RequestGPUs"); ok && n > 0 {
		res.Gpu = &model.GpuSpec{Count: int(n)}
	}
	return res
}
