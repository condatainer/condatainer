# internal/scheduler/htcondor

## Submit

- A submit of more than one rank is refused.
  - A vanilla job is one HTCondor slot on one machine, and MPI across machines needs the parallel universe.
  - MPI inside one container needs nothing from CondaTainer: the script asks for one large job and runs its own `mpiexec`.
- A job asks for the memory of its one rank, whether the spec gave it per node or per CPU.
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
- A job has no account. Its `accounting_group` is a fairshare group, so it fills the partition and the account stays unset.
- An array keeps its `.sh` and `.sub`, since every task reads the one script and none knows it is the last.
- The limit of an array is `max_materialize`, the jobs of a cluster in the queue at once. It needs no setup by the site, as `concurrency_limits` would.
- A dependency is not supported, since that would need DAGMan.
- An array was run with a limit and without one. The limit held, every task ran, and a task that ended first left the script for the rest.

## Machines

- `condor_status` is asked for every slot but the dynamic ones. `-compact` prints one slot for a machine that is cut in fixed slots.

## Jobs and cancel

- Measured on HTCondor 26.0.3:
  - `condor_q -af JobStatus` exits 0 and prints nothing for a job that has left the queue, and for an ID that never existed.
  - With the schedd stopped or not answering it exits 1, so no output with exit 0 is a job that is gone.
  - Between two tasks of an array with a limit it still prints a line, since the next task is in the queue before the last one leaves.
  - `condor_rm` exits 1 for a job that is gone, `Couldn't find/remove all jobs in cluster`, and with the schedd stopped, `Can't find address for schedd`. Only the text tells them apart.
  - A job held with `HoldReasonCode` 6 is one whose script could not be run. It would stay in the queue and keep its build lock, so it reads as failed.
  - `condor_status` exits 1 with its own message when the collector is stopped.
  - `JobStatus` 5 is a held job. A job suspended with `condor_suspend` still shows 2, running, so it reads as running.

## Job variables

- HTCondor sets no variable with the request. The reader takes `CpusProvisioned`, `MemoryProvisioned` and `GpusProvisioned` from the job ad, what the slot gave.
- `CUDA_VISIBLE_DEVICES=10000` is set in a job without GPUs, to hide them. The GPU count is never read from that variable.

## To verify

What the code assumes and no run has shown. Check each on the real scheduler, then move the result to its section.

- `JobStatus` 7 reads as suspended.
