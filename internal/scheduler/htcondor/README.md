# internal/scheduler/htcondor

## Submit

- A submit of more than one rank is refused.
  - A vanilla job is one HTCondor slot on one machine, and MPI across machines needs the parallel universe.
  - So `universe = parallel` leaves a submit file unparsed. It would run as one rank.
  - MPI inside one container needs nothing from CondaTainer: the script asks for one large job and runs its own `mpiexec`.
- A job asks for the memory of its one rank, whether the spec gave it per node or per CPU.
- `request_memory` is written with a unit, `300MB`. A site refuses a bare number with `SUBMIT_REQUEST_MISSING_UNITS = error`.
  - 24.0 and 26.0 have that rule, and 9.0, 10.0 and 23.0 ignore it. All five take `300MB`.
- A site warns with `SUBMIT_REQUIREMENT_x_IS_WARNING`, and `condor_submit` prints it to stderr. Measured on 9.0 to 26.0.
- A memory is rounded up to a MB, as HTCondor does: `0.3GB` is 308. Measured on 9.0, 24.0 and 26.0.
- Every line of a user's submit file reaches the job, but those that describe the user's own executable.
  - Sites give meaning to names of their own, such as `+JobFlavour`, so no list of keys can be complete.
  - A dropped line that would have an effect gets a warning. `queue` is one, since a run is one job.
  - The user's `requirements` and `periodic_remove` are joined with CondaTainer's, since the last line of a key wins.
- A job over its memory is held with code 34, and `periodic_remove` then ends it. It would stay in the queue and keep its build lock.
  - Memory is enforced only where the site has cgroups for it.
- The time limit is written as `periodic_remove`. HTCondor itself ignores `+MaxRuntime`, which stays for the sites that read it.
  - `allowed_execute_duration` holds a job instead. It would stay in the queue and keep its build lock.
  - HTCondor checks about once a minute, so a job can run that much longer.
- The job script is read when the job starts, so a shared job file name would run another job's script.
- So a run that was stopped leaves the script for the next one. HTCondor holds a job whose script is gone, and it never runs again.
  - A run cannot tell an eviction from a cancel, so a job stopped with `condor_rm` leaves its script behind.
- A job that runs again replaces its log. Measured on 26.0.3 with `condor_vacate_job`. The tasks of an array open their own logs and add to them.
- A submit file with no time gets no limit from CondaTainer. A site has names of its own for it, such as `+JobFlavour`, and the default would end a job that the site lets run longer.
- `HOSTNAME` is set in the job script. `getenv = True` brings the one of the submitting shell, and bash keeps it. Measured on 24.0 with two machines.
- An account and a GPU type have no line here, and a warning says so. Names of GPU models differ between machines, so a type is not written as `require_gpus`.
- A job has no account. Its `accounting_group` is a fairshare group, so it fills the partition and the account stays unset.
- An array keeps its `.sh` and `.sub`, since every task reads the one script and none knows it is the last.
- The limit of an array is `max_materialize`, the jobs of a cluster in the queue at once. It needs no setup by the site, as `concurrency_limits` would.
- A dependency on a job that exists is refused, since HTCondor has none and a DAG cannot wait for a job outside it.
- An array was run with a limit and without one. The limit held, every task ran, and a task that ended first left the script for the rest.

## Jobs that wait for each other

- The jobs of a graph that are linked go to DAGMan as one DAG. A job that waits for nothing and has nothing waiting for it is a plain job.
- One ID stands for the whole DAG, since DAGMan submits a job only once its parents ended. Every build's lock has that ID.
  - Each job carries it as `CntDagJob`, to know its own lock. `DAGManJobId` is also set in a job of a DAG the user wrote.
  - The lock of a build that was killed looks active until the rest of the DAG ends. A build that fails removes its own.
- A node that waits for a job submitted earlier is refused before anything is submitted. `create --needed-by` and `project restore` can meet one.
- `condor_submit_dag` takes a DAG in `/tmp`, and DAGMan then ends at once, since `DAGMAN_USE_STRICT` makes a log there an error. So it is refused here.
- `-UseDagDir` lets the DAG name its files by relative paths. A path with a space cannot be written in one.
- `-append 'getenv = True'` passes the shell's variables on. DAGMan gets few of them by default, and its jobs inherit from it.
  - `-import_env` passes them too, but writes them all, tokens included, into a file that everyone can read.
  - A variable whose value holds `;` is empty in a job of a DAG. A plain job gets it.
- `-AutoRescue 0`, since a retry is a new graph of what is still missing.
- DAGMan looks at its jobs every 5 seconds, so about 10 seconds pass between a parent's end and its child's start.
- A DAG leaves its folder of 8 files beside the job logs, and one more when it failed. `.dagman.out` says why.
- `jobs` on the ID of a DAG also asks for its jobs with `DAGManJobId`. `-since` ends the search of the history at the DAG's submission.
- Measured on 9.0, 10.0, 23.0, 24.0 and 26.0, with a DAG that ends well, one with a failed parent and one that is cancelled.
  - Real builds ran on 10.0 to 26.0. The container of 9.0 has a glibc older than Apptainer needs.

## Machines

- `condor_status` is asked for every slot but the dynamic ones. `-compact` prints one slot for a machine that is cut in fixed slots.

## Jobs and cancel

- Jobs are read as JSON with the attributes named, since a whole ad holds the job's environment. Measured on HTCondor 26.0.3:
  - `condor_q` exits 0 and prints nothing for a job that has left the queue, and for an ID that never existed.
  - With the schedd stopped or not answering it exits 1, so no output with exit 0 is a job that is gone.
  - An ended job is in neither the queue nor the history for about a second. So an ID that neither has is looked up in the history again after 2 seconds.
  - `MemoryUsage` is an expression in the JSON, so the memory is `ResidentSetSize`.
  - `RemoteWallClockTime` is 0 while the job runs.
- The state of a job is asked of `condor_q` alone. `condor_history` can read its whole file for one ID, and the state is asked for again and again.
  - So an ended job is `notfound` to a lock or a helper, and `jobs <id>` says how it ended.
- With `max_materialize` a task that is not made yet is in no answer. `JobMaterializeNextProcId` and `TotalSubmitProcs` give the ones that are left, and they are shown as pending.
  - Whole clusters are asked for, since the queue knows such a task only from the others.
  - `condor_rm` does not find it. Only cancelling the array stops it.
- `condor_q` prints a single job as `196.0`, so that form is taken for job `196`.
- `condor_rm` with several clusters exits 0 and prints one line, even when one of them is gone. For a task that is gone it exits 1 and names it.
  - So the clusters share one call and each task has its own.
  - It exits 1 for one cluster that is gone, `Couldn't find/remove all jobs in cluster`, and with the schedd stopped, `Can't find address for schedd`. Only the text tells them apart.
- `JobStatus` 5 is a held job. A job suspended with `condor_suspend` still shows 2, running, so it reads as running.
- A hold that no job leaves by itself reads as failed. The job would stay in the queue and keep its build lock.
  - `HoldReasonCode` 6 is a script that could not be run, 34 the memory, and 46 and 47 a time limit.
  - Such a job is still listed, since only a cancel removes it. Its note is `HoldReason`.
- `RemoveReason` tells a `condor_rm` from `periodic_remove`, and both have `JobStatus` 3.
  - One `periodic_remove` ends a job for its time and for its memory. `LastHoldReasonCode` 34 says memory, and a run of at least `MaxRuntime` says time.
  - The memory was measured on 24.0 with a job that used too much.
- `condor_status` exits 1 with its own message when the collector is stopped.

## Job variables

- HTCondor sets no variable with the request. The reader takes `CpusProvisioned`, `MemoryProvisioned` and `GpusProvisioned` from the job ad, what the slot gave.
- `CUDA_VISIBLE_DEVICES=10000` is set in a job without GPUs, to hide them. The GPU count is never read from that variable.

## To verify

What the code assumes and no run has shown. Check each on the real scheduler, then move the result to its section.

- `JobStatus` 7 reads as suspended.
- `GPUsProvisioned` is shown as the GPUs of a job. No job with real GPUs was run.
- A site that limits or forbids DAGMan on its submit host.
- A site with several submit hosts. The queue and the history are those of one of them.
