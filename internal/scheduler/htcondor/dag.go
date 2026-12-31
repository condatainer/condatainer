package htcondor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/condatainer/condatainer/internal/scheduler/command"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/utils"
)

// dagJobAttr is the attribute of a job in a DAG of ours that holds the ID SubmitGraph returned.
// DAGManJobId says the same, but a job submitted from a DAG of the user's own has it too.
const dagJobAttr = "CntDagJob"

// dagRefusedRoot is where DAGMan does not keep its logs. condor_submit_dag takes the DAG, and it then ends at once.
var dagRefusedRoot = "/tmp/"

var errDagInTmp = errors.New("HTCondor does not run jobs that wait for each other when their files are in /tmp. Set build.logs_dir to a folder elsewhere")

// dagUsualRe matches the lines that condor_submit_dag prints for every DAG, beside those of condor_submit.
var dagUsualRe = regexp.MustCompile(htcondorUsualRe.String() + `|^-{20,}$|^(File for submitting this DAG|Log of )[^:]*: `)

// SubmitGraph submits the jobs as one DAG, whose ID stands for all of them.
//   - The DAG has a folder of its own beside the scripts, since DAGMan writes its logs there.
//   - A refused DAG leaves no folder. An interrupted submission and one without an ID keep it, since the DAG may run.
func (h *htcondorClient) SubmitGraph(ctx context.Context, jobs []model.WrittenNode) (model.JobID, error) {
	bin := command.Sibling(h.condorSubmitBin, "condor_submit_dag")
	if bin == "" {
		return model.JobID{}, fmt.Errorf("condor_submit_dag not found beside %s; it submits jobs that wait for each other", h.condorSubmitBin)
	}
	last := jobs[len(jobs)-1].Script
	dir := strings.TrimSuffix(last, filepath.Ext(last)) + ".dag"
	if strings.HasPrefix(dir, dagRefusedRoot) {
		return model.JobID{}, errDagInTmp
	}
	dag, err := writeDag(dir, jobs)
	if err != nil {
		os.RemoveAll(dir) //nolint:errcheck
		return model.JobID{}, err
	}

	// DAGMan starts without the shell's variables, and its jobs inherit from it.
	output, err := command.Run(ctx, "HTCondor", "submit", bin, "-UseDagDir", "-AutoRescue", "0", "-append", "getenv = True", dag)
	if err != nil {
		if ctx.Err() == nil {
			os.RemoveAll(dir) //nolint:errcheck
		}
		return model.JobID{}, model.NewSubmissionError("HTCondor", filepath.Base(dag), string(output), err)
	}
	return h.submittedID(ctx, output, dagUsualRe)
}

// writeDag writes the DAG of jobs into dir and marks their submit files as part of one. It returns the path of the DAG.
//   - A node is named by its place, since a job name can hold a character that a DAG does not take.
//   - The submit files are named relative to dir, since a DAG has no way to write a path with a space.
func writeDag(dir string, jobs []model.WrittenNode) (string, error) {
	nodes := make(map[string]string, len(jobs))
	var lines, edges strings.Builder
	for i, job := range jobs {
		node := fmt.Sprintf("b%d", i)
		nodes[job.Name] = node
		path, err := filepath.Rel(dir, job.Script)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&lines, "JOB %s %s\n", node, path)
		if len(job.After) > 0 {
			edges.WriteString("PARENT")
			for _, parent := range job.After {
				fmt.Fprintf(&edges, " %s", nodes[parent])
			}
			fmt.Fprintf(&edges, " CHILD %s\n", node)
		}
		if err := markDagJob(job.Script); err != nil {
			return "", err
		}
	}
	if err := utils.MkdirAllShared(dir); err != nil {
		return "", err
	}
	dag := filepath.Join(dir, filepath.Base(dir))
	return dag, writeFile(dag, lines.String()+edges.String())
}

// markDagJob makes the job of a submit file carry the ID of its DAG, which only DAGMan can fill in.
func markDagJob(submit string) error {
	text, err := os.ReadFile(submit)
	if err != nil {
		return err
	}
	return writeFile(submit, "+"+dagJobAttr+" = $(DAGManJobId)\n"+string(text))
}

func writeFile(path, text string) error {
	f, err := utils.CreateFileWritable(path)
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	return errors.Join(err, f.Close())
}
