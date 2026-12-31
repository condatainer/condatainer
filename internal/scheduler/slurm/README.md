# internal/scheduler/slurm

## Directives

- A SLURM directive that changes the CPUs, ranks or nodes a job gets, in a way the geometry cannot hold, leaves the script unparsed.
  - A `--nodelist` longer than `--nodes` is one, since it raises the node count.
- `--mem=0`, `--mem-per-cpu=0` and a time of zero or `UNLIMITED` mean all of it, which no figure can hold. They pass through, and the job then exports no `MEM`.
- `--gpus=N` with no node count and one rank is N GPUs on one node, since one process uses the GPUs of its own node only.
- Several ranks with no node count, or with different numbers on the nodes, keep `--gpus-per-task` or `--gpus` in the header.
  - Slurm chooses the nodes when the job starts, and they can hold different numbers of ranks. No number of GPUs per node is right.
  - Measured on 23.11 with four nodes: 5 ranks with one GPU each were placed as 2, 2 and 1.
- Several GPU types in one request leave the script unparsed, since a job has one GPU type.

## A job that runs again

- Slurm empties the log of a job that it requeues, so a job is submitted with `--open-mode=append`.
  - The script empties the log on the first run, since a build uses one log name every time. `SLURM_RESTART_COUNT` is unset then.
  - A script's own `--open-mode` stays, and its log is then not emptied.
  - Measured on 23.11.4 with `scontrol requeue`, for a job and for the tasks of an array.
- A requeued job is `PENDING` for about two minutes, the site's delay before it may start again.

## Submit

- A site warns or refuses with `cli_filter.lua`, whose text comes as it is, or with `job_submit.lua`, whose lines start with `sbatch: `.
  Measured on 20.11 and 24.11.
- `sbatch` prints only `123` or `123;cluster` for a script with `--parsable`, so a line of that form is the ID too.
  - A site can print lines of its own, so it counts only when there is one such line.
  - Measured on 20.11, 21.08, 22.05, 23.11 and 24.11. `SBATCH_PARSABLE` and `SBATCH_QUIET` in the shell do nothing.

## The shell's `SBATCH_` variables

- `sbatch` takes the command line over an `SBATCH_` variable, and that over a `#SBATCH` line. The header of a job follows that order: our flags, the variables, the script.
  - Variables for the time, memory, GPUs, partition, account, name and log paths are read. The others are left to `sbatch`.
  - A build keeps its own name and log, and so does a helper, since their logs are read by path. A helper also keeps its time when the shell lifts the limit.
- The header's value is repeated on the command line of `sbatch` for each variable that is set, so a job always gets its header.
  - The variables stay in the environment, since the job inherits it and may submit jobs itself.
- `sbatch` runs without `SBATCH_GPUS_PER_NODE`, `SBATCH_GPUS` and a GPU in `SBATCH_GRES`. The job does not inherit them.
  - `SBATCH_GPUS=2` beside `--gpus-per-node=1` asks for both. On 24.11 that is two nodes.
  - `--gres=none` does not clear a `SBATCH_GRES`.
- `SBATCH_MEM_PER_CPU` does not change a script with `--mem`, nor `SBATCH_MEM_PER_NODE` one with `--mem-per-cpu`.
- `SBATCH_OUTPUT` and `SBATCH_ERROR` are not read by `sbatch` 20.11. They are read here on every release.
- Measured on 20.11 and 24.11.

## Job variables

- `SLURM_CPUS_PER_TASK` is per rank.
- Memory is read per CPU before per node. A job with `--mem-per-cpu` can also carry a `SLURM_MEM_PER_NODE` that is not CPUs times per-CPU memory.
- `MEM` in a job is what Slurm gave it, which a variable or the site can make differ from the request.
  - Only the variable of the form the script asks with is read. In a job submitted from another job, the other one can be the outer job's.
  - With `scheduler.slurm.emit_mem` off the script asks for no memory, so no variable is sure to be this job's, and `MEM` is the script's.
  - `SBATCH_MEM_PER_NODE=0` gives the whole node. 24.11 then sets no variable, and `MEM` is the script's.
  - Measured on 20.11 and 24.11.
- `SLURM_TASKS_PER_NODE` lists the ranks of each node, such as `8,4` or `2(x3)`. Measured on 23.11 with four nodes.
- A job reports memory only when the user asked for it with `--mem` or `--mem-per-cpu`.

## Cluster limits

- Partitions come from one grouped `sinfo -e` call, never `sinfo -N`.
  - The node-based listing is orders of magnitude slower on a large cluster.
  - `-e` keeps nodes of different memory in separate rows. Without it `sinfo` shows only the smallest, as `748G+`.
- Idle nodes and CPUs come from `%F` and `%C` of the partition call, so they add no call.
  - A node with any job counts as allocated, so idle nodes understate the room. Idle CPUs are shown too.
  - Idle CPUs are those of nodes that take jobs. The total includes down and drained nodes.
- Idle GPUs come from a second grouped `sinfo -e -O` call, since `GresUsed` exists only in `-O`.
  - It covers only the partitions that have GPUs, and never uses `-N`.
  - Each row carries the partition, CPUs, memory and GPUs, so it finds its node type without a node list.
  - Only idle, mixed and allocated nodes count. State flags such as `-` and `*` are stripped first.
  - Each partition counts its own nodes. One node is in many partitions, so figures are never added across them.
  - A cut value or an unreadable line leaves the figure unreported, since a wrong figure is worse.
  - A failed call leaves the figures unreported and does not fail the listing.
- A call to `sinfo` runs without the user's defaults for that tool.

## Jobs and cancel

- A Slurm release that lacks an option is asked again without it. The release is not asked for, since a site can patch its tools.
  - `squeue --expand-patterns`, and the `sacct` fields `StdOut` and `StdErr`, start in 24.05. Without them a queued job's log path keeps its `%j`, and an ended job has none.
  - `sacct --array` starts in 23.02. Without it `sacct` joins the tasks that wait in one row, and `squeue` lists those.
- `scancel` gets `--user` with the numeric ID. `scancel --me` starts in 22.05.
- `scontrol` is not called. `squeue -t all` gives the same records.
- `JobID` is the raw ID of each array element, so a task comes from `ArrayJobID` and `ArrayTaskID`.
- `tres-alloc` prints 1536 MB as `1.50G`. `sbatch` refuses a fraction, so one is read there and not in a script. Measured on 20.11 and 24.11.
- Whether `tres-alloc` counts GPUs depends on the site.
  - Where it does not, the request fields are read. 20.11 writes `gpu:2` there, 21.08 and 22.05 `gres:gpu:2`, and 23.11 and later `gres/gpu:2`.
  - `tres-per-task` has the CPUs too from 23.11 on, and `=` for `:` from 24.11 on: `cpu=2,gres/gpu=1`. It is multiplied by `NumTasks`.
  - `tres-per-socket` is multiplied by the sockets of `sct`. Slurm refuses `--gpus-per-socket` without `--sockets-per-node`.
  - Measured on 20.11, 21.08, 22.05, 23.11, 24.11 and 25.11.
- `sacct -X` zeroes `TotalCPU`, so `sacct` runs without it.
- `squeue` and `sacct` give different exit codes for a job the scheduler ended.
- `scancel --me` is silent and exits 0 for a job of another user.
- One malformed ID makes `scancel` cancel none of the call, so only found IDs are passed.
- Slurm has no state for a held job. It is `PENDING`, and only the reason says held, so every call that reads a state reads the reason too.
  - Measured on 23.11.4: `JobHeldUser`, `JobHeldAdmin`, and `job requeued in held state` after `scontrol requeuehold`.
  - A suspended job is `SUSPENDED`. Only an admin can suspend one.
- Measured on Slurm 25.11:
  - `scancel` exits 0 and prints nothing for an ID that never existed and for a job that has finished.
  - `scancel` with the controller unreachable exits 8 and prints `Unable to contact slurm controller (connect failure)`.
  - `squeue -j` exits 1 for an ID with no record, and prints `Invalid job id specified`. With the controller unreachable it exits 1 and prints `Unable to contact slurm controller (connect failure)`.
  - Only the output text tells a gone job from an unreachable controller, for `squeue`.
- Measured on Slurm 26.11:
  - `squeue -j` with several IDs exits 0, prints the ones it knows and leaves out the others.
  - `squeue` applies a user's `SQUEUE_STATES`, `SQUEUE_PARTITION` and `SQUEUE_USERS` to a call that names a job, and then prints nothing for a live one.

## Excluded nodes

- A script's directive `--exclude` is read.
- A short name is refused when the node is registered by its full name.

## Running inside a job

- `srun --jobid J --overlap` runs a process on the job's node.

## To verify

What the code assumes and no run has shown. Check each on the real scheduler, then move the result to its section.

- The states `REQUEUE_HOLD` and `RESV_DEL_HOLD` read as held, and `STOPPED` as suspended.
- Any other reason with the word held in it reads as held.
