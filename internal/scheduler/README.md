# internal/scheduler

One interface over SLURM, PBS, LSF and HTCondor: submit, parse a script's directives, read the job's resources.

- What was run on a real system:
  - SLURM is the tested target, run on a cluster.
  - HTCondor 26.0.3 was run end to end in a docker container: submit, arrays, status, cancel, partitions and the variables a job gets.
  - PBS Pro 19.0.0 and OpenPBS 23.06.06 were run in docker containers: submit, arrays, dependencies, status, cancel, partitions and the variables a job gets.
    - A job ran in a container on OpenPBS only, since the PBS Pro image has a glibc older than Apptainer needs.
    - MPI ran on OpenPBS, with MPICH and with Open MPI built for PBS, on one machine and across two.
  - LSF 10.1.0.15 (Community Edition 10.2.0.15) was run in two docker containers: submit, arrays, dependencies, status, partitions, chained builds and ranks across two machines.
- What belongs to one scheduler is in its own section at the end: Slurm, PBS, LSF and HTCondor.

## Directives

- A script's directives are parsed by whichever scheduler wrote them, then translated to the host.
  - A different script scheduler is a warning, not an error.
- Parsing has two stages.
  - Job control (name, output, partition) is critical, and an error stops it.
  - Resource geometry is best effort.
- **Unparsed.** When geometry cannot be resolved, `run`, builds and restore refuse the script, since there is nothing to regenerate it from.
  - Callers tell the three states apart: no directives, parsed, unparsed.
- A directive that changes the CPUs, ranks or nodes a job gets, in a way the geometry cannot hold, leaves the script unparsed.
  - Passing it through would make the exported `NCPU`, `MEM` and `NRANK` wrong.
  - Other directives pass through as written.
- A line may hold several options, and a short option its value joined, as the scheduler reads them.
  - An option that is not read is written before the values CondaTainer writes, which replace it. So an unread form of a resource is lost, not only unknown.
- The part of a line with no field passes through, and the rest is read.
- `RawFlags` keeps every original directive, one option each. Only what is not absorbed goes to `RemainingFlags`.

## Stopping a job

- SLURM sends SIGTERM to the job script alone, and kills the rest of the job as soon as the script ends.
  - So the script passes the signal on and waits. `condatainer` can then unmount a writable image and remove its workspace.
  - A helper's job has a trap of its own, since it also records how the run ended.

## Resource priority

- The defaults are the `scheduler.ncpu`, `scheduler.mem` and `scheduler.time` settings.
  - Every parser starts from them, so a script that sets some resources gets the rest from the settings.
- A run takes each resource from the first of these that sets it: job's allocation > flags > script's resources > defaults.
  - The job's allocation counts only in a job with one rank. Flags are ignored there.
  - The job's allocation is the `CNT_*` exports of the job script, else the scheduler's own variables.
- A build passes its own defaults, and the script layer applies only when it has directives.
  - A script without any gets scheduler defaults filled in, and those must not replace the build's.

## Run and submit

- A script either runs where the process is, or becomes a new job. The two sides have separate rules.
- A run is in place in a container, and in a job without `--submit`. Any other script with resources is submitted, and so is any `--submit`.

Run side.

- The allocation of a job with one rank is the run's resources, and it wins over the script's headers.
  - A run in a job sets them from the job's size every time, so `NCPU` always equals `CNT_NCPU`.
  - A job that CondaTainer's job script started has the same values already.
  - Outside a job the script and the flags decide, and they set the variables.
  - A job that reports no memory gets `MEM` from the script's `#MEM` or the `scheduler.mem` setting, and a warning says it is a guess.
    - The fallback keeps `MEM` set. A tool that takes `--localmem $MEM_GB` fails without it, and a tool left to its own default may take most of the node.
    - A script whose directives did not parse has no fallback. It gets the job's memory or none.
- A job with more than one rank, an MPI job, is not read.
  - `mpiexec` and the tool place the ranks, and each rank gets the MPI library's variables.
  - The only read of ranks is their count, as a yes or no, from `CNT_NRANK`.
  - A job started without CondaTainer has no `CNT_NRANK` and counts as one rank. Its size is the user's to read from the scheduler's own variables.
  - Only an unset `OMP_NUM_THREADS` is filled, from the CPUs of one rank.
- `-c`, `-m`, `-t` and `-g` have no effect in a job, since the allocation is fixed.
  - They warn and never fail, so one wrapper command works on a laptop and in a job.
  - A flag is checked even when it has no effect, so a typo fails the same way everywhere.
- Outside a job the flags change the variables the script sees.
  - Time is not one of them. Nothing in a run enforces or exports a time, so only a submit has one.
- `OMP_NUM_THREADS` is a default, not a setting. A value already set stays, unless `-c` is typed outside a job.
  - Only a run sets it. A job script, a helper job and a build do not.
  - A value from the submitting shell reaches the job, and the run in the job fills it only when it is unset.
  - A helper script that wants the same default writes `export OMP_NUM_THREADS=${OMP_NUM_THREADS:-$NCPU}` itself, since `NCPU` is exported to it.
- A script with no resources runs with the defaults.
- A run sets `CNT_RUN_TMPDIR`, in a job or not. No scheduler variable for a temporary directory is set at every site.
  - The run sets it and not the job script, since the directory is only known on the compute node.
  - It is worked out in every run. An inherited value could name a directory of the job that submitted this one.
  - `TMPDIR` is left as the site set it. A site can use a `/tmp` in memory on purpose, so the script decides.
- `exec` and `e` run a tool as it is, and set only `NCPU`, as a convenience.
  - They set it from the job's CPUs in a job with one rank, every time. A job with more than one rank gets none.
  - A shell opened in a job that no job script started, such as `salloc` or `srun --pty`, has no header exports, so it would have no `$NCPU` to use.
  - They never set `OMP_NUM_THREADS` or the layout variables.

Submit side.

- A submitted job is a new job. The job that submits it never supplies its resources, whether it is a job, a container or a login node.
- `--submit` of a script with no resources uses the defaults, as any job does.
- A node count the script does not set is not written, and the scheduler places the ranks.
- `-m` is memory per rank.
  - With one rank it is the memory of the node, as typed.
  - With more it is per CPU, which rounds up, since the ranks per node may be unknown.
- A run's job files are named `<script>_<YYYYMMDD_HHMMSS>`, and a name that is taken gets `-2`, `-3`, ...
  - A loop of submits puts several in one second, and a shared name would run one job's script for another.
  - The name is taken by creating the job script only when its path is free, so two processes never take one name.
  - `-N`, not `_N`: an array's per-element logs are `<name>_<index>_<arg>.log`, which `_N` would make ambiguous.
  - A finer timestamp would lengthen every path, and paths have a length cap.
  - A build or restore job keeps one name per target and rewrites its file.

Both sides.

- The real run and the dry run read one list of refusals, so they never disagree.
  - `--array` needs a submitted job.
  - `--writable` is refused with `--array`, with more than one rank, and in a job with more than one rank, since a writable overlay is locked to one process.
  - Ranks need `mpiexec` on `PATH`. A scheduler can refuse them too.

## Resource headers

- `#NCPU:`, `#MEM:`, `#TIME:` and `#GPU:` ask for resources without naming a scheduler. `scheduler/jobrequest` holds their grammar and the line choice.
- The headers come decoded by the reader of the script's kind, a run script's with the slots bound by the caller. The scheduler never reads them again from the file, so a run and its dry run read one model.
  - A conditional header chooses its line only when the headers are the source of the resources.
  - A script whose directives set resources refuses a conditional header, since ignoring it would hide the condition.
- Only the scheduler knows the directive prefixes. The dashboard asks it whether a recipe's text holds one.
- A helper's resource headers come decoded as `jobrequest.Resources`, one line each. `PlainResources` turns them into the defaults its flags and the dashboard override, since a helper submits no script with them.

## Which source a script is read from

- The resources come whole from the first source that sets one: the current scheduler's directives, the `#KEY:` headers, another scheduler's directives.
  - They are never merged field by field, since one script would mean different jobs depending on which lines were read last.
  - A directive sets a resource when the resource parser records it. A flag neither parser records, such as `--qos`, passes through and does not hide the headers.
  - Directives whose resources do not parse stay unparsed. The headers do not replace them.
- Job control is read from both the directives and the headers: name, output, error, partition and account.
  - A field named in both is refused, since one script would name two values.
- A header is written for no scheduler, so nothing in it is translated.
- Another scheduler's directives lose their partition and account on translation, because those names belong to one cluster.
- Any resource or job header makes the script a job, as any directive does.
- A submit description file keeps its own rules and reads no header.

## Paths in a job script

- A path in a directive line is double-quoted when it has a space, a quote, a backslash or `#`.
  - `sbatch` splits the line at spaces, and an unquoted `#` starts a comment.
- A path read from a script's own directive is unquoted first, so it is not quoted twice.
- HTCondor takes the rest of a submit file line as the value, so its paths are not quoted.
- A control character is refused. No quoting keeps a newline inside a line.
- `%` is not escaped, so a path can use the scheduler's filename patterns.

## Script directives

- A scheduler reads its directives from the header block of a script and stops at the first command. A directive after it is ignored and warned about.
- Reading the same lines keeps one script meaning one thing, whoever reads it.
- A submit description file is not a script and is read whole.

## Normalized variables

- Recipes and scripts read `$NCPU`, `$MEM` and `$MEM_GB` on every scheduler, so they never learn a scheduler's own names.
  - `NCPU` is the CPUs of one rank, not threads. `MEM` is the memory of one rank, in MB.
  - `NNODE`, `NRANK` and `NRANK_PER_NODE` give the layout. Only a job script header exports them. A run, `exec` and `e` never set them. Only `CNT_NRANK` is read back, for the rank count.
- Every job script exports the variables, written by one helper for all four schedulers.
  - Each is exported under its short name and as `CNT_<name>`. `OMP_NUM_THREADS` is not one of them.
  - A job with no parsed spec exports nothing.
  - One `unset` line of every name and its `CNT_` copy comes first, so a layout variable the submitting shell had, and this job leaves out, does not survive.
- Which scheduler can be used and which scheduler's job this is are two questions. `Find` answers the first from the commands on `PATH`, `JobKind` the second from the job's variables.
  - A container in a job, and a compute node at some sites, have no scheduler command. The job's ID and resources are still needed there: a build job knows its own lock by the ID.
- `CurrentJobResources` reads the CPUs, the memory, the GPUs and the rank count. The rank count is `CNT_NRANK` only.
  - It reads the `CNT_` copies first, so a user's own `NCPU` cannot change what is read. Only then does it read the scheduler's own variables.
  - The exports describe the job as submitted. `CNT_JOB_ID` records which job that is, as the value of the scheduler's variable that every job has.
  - A job that a script inside another job submits by hand inherits the other job's exports. They are not read, since `CNT_JOB_ID` differs. Its shell still holds them under the short names until a run sets its own.
  - An `srun` or `mpiexec` step inherits them too, and a step with another shape reads the job's values.
- Each reader works without the `CNT_` exports, since a job submitted without CondaTainer has none.
  - A reader reads the variables its scheduler documents. A scheduler that documents none with a running job's memory gives none.
- `NRANK_PER_NODE` is absent when the layout is free, not defaulted.
- When ranks do not divide evenly across nodes, ranks per node rounds up. The script then enforces the layout the memory figure assumed.
- A build is one rank, so its `NCPU` is all the CPUs it was given.

## Partition and account

- Both are routing and billing strings, not resource geometry.
- They are rendered to each scheduler's own directive and never validated. A name is valid on one cluster and meaningless on another.
- They are cleared on cross-scheduler translation for the same reason.

## Cluster limits

- Idle figures are optional. A scheduler that does not report them leaves them unset, and the table omits what they fill.
  - Idle is a hint. Reservations, account limits and shared nodes can still keep a job waiting.
- A figure the scheduler gives as a minimum is reported as a lower bound, never as exact.
- The JSON lists node types exactly. The table joins types whose memory is within 10%, so a few MB do not add a row.
- The partition table never cuts a value. A GPU type is copied into a job request, so it stays whole.
- A GPU type keeps the CPUs and memory of its own nodes.
  - A partition's own figures are the largest over its node types, so they do not describe a GPU node.
- The JSON always lists every partition with its state.
- A partition with no default is normal.
  - The site's submit plugin may choose one, so a job names no partition unless the user does.

## Jobs and cancel

- The model is scheduler-neutral, so another scheduler adds no command or table code.
  - A scheduler without it is refused by name. There is no half implementation.
- Call counts are fixed, since each call loads the scheduler's server.
- The table fits the terminal by cutting NAME, NODE and NOTE. `--no-trunc` and output that is not a terminal cut nothing.
- A listing reads the times, log paths and process layout only for `--json` and `--detail`. The table does not show them.
- A call runs without the user's defaults for that tool, with a standard time format.
  - They reshape the output, and no option switches each of them off.
- Output is read at fixed widths with a delimiter check, since a job name may hold the delimiter.
- A state the map does not know is `unknown`, never a guess.
- An exit code is reported only when the job's own program ended it.
  - When the scheduler ended the job, the code is its kill, and its tools can disagree on it.
- A job counts as gone only when the scheduler says so about that ID. A build lock is freed and a helper is closed on that answer.
  - A failed or timed-out call says nothing about the job, whatever tool made it.
  - A tool whose words for a missing job are not known always gives a failure. A stale lock is then removed by hand, which is better than two builds of one target.
- A failed cancel is an error with the tool's message. The caller asks for the state to learn whether the job is gone.
- A job is asked about only on a host with its scheduler type, since IDs of two schedulers can be equal.
- An ID with no record is `notfound`, never `success`.
  - A failed history call is `unknown`, unless the site says it keeps no history.
- A waiting job's start and a running job's end are estimates, so they are not reported.
- Ownership comes from the listing of the user's jobs, not from the cancel tool.
  - The tool's output is not trusted to say what it cancelled.
  - Output that names no ID it was given fails the whole call.
- Peak memory is a lower bound, and CPU time depends on the site's accounting.
- Ranks per node are shown only when the user fixed them.
  - Otherwise the scheduler places the ranks, possibly unevenly, and only the totals are known.

## Excluded nodes

- Each scheduler's script writer adds `scheduler.exclude_nodes`, so run, build, restore and helper jobs all get it.
- Priority is the config list, then the script's own directive, then `--exclude-nodes`. Each replaces the one before, and an empty `--exclude-nodes` clears it.
- Config layers merge, so a site's list and a user's both apply.
- A translated script does not carry the list. Node names mean nothing on another cluster.
- Names are plain host names, as the scheduler prints them.

## The job's environment

- Every job gets the whole submit environment, on every scheduler.
  - The install, the Apptainer path and an MPI library all arrive through variables a module sets. A job without them fails far from the cause.
  - Nothing is re-exported in the script.
- A script's own limit on the environment is replaced, and the user is told. Variables it added are kept.
- A site's submit plugin that strips the environment is out of reach.
- A job's command names the binary by its full path, so the job runs the version that wrote its script.

## Dependencies

- `Submit` refuses a dependency the scheduler cannot express instead of dropping or downgrading it.
- `run` checks before it builds or submits anything, so a refusal leaves nothing half-submitted.

## Running inside a job

- `NodeExec` runs a process on a running job's node, for the dashboard's scheduler connect mode.
- Only SLURM has it, since no other scheduler has a command verified to work from outside the job.

## Schedulers

- What is known without a cluster is a `Kind`. What runs a scheduler command is a `Client`.
  - A script is read and written on a machine that has no scheduler, so neither may need a `Client`.
  - A `Client` exists only when its submit command was found, so no caller asks whether it is available.
- A reader and a writer of directives get the submit command of this machine as a `Host`, and never look for it themselves.
  - Only LSF needs it, to ask what a plain memory request means at the site.
- A feature that only some schedulers have is an interface of its own (`JobLister`, `NodeExec`), not a method that fails on the others.
- `cmd` asks a field of the `Kind`, such as `MultiRank`, and never compares a scheduler's name. A new scheduler then needs no edit there.
- `kinds` is the one list of schedulers, in search order. A new scheduler is a `Kind` in it and two files: `<type>.go` for its directives, `<type>_client.go` for its commands.
  - `jobenv` keeps its own list, since it may import no other package. A test holds the two together.
- One function writes every job script, and a row supplies only what its scheduler does differently.
  - A fix to the shared text reaches the schedulers that nobody here can run.

## Settings

- The `scheduler.*` keys are declared in `settings.go`, and a key for one scheduler type in that scheduler's file (`scheduler.slurm.emit_mem` in `slurm.go`).
  - Removing a scheduler removes its keys with it.
- Whether jobs are submitted is `CanSubmit()`, not a key. It needs `scheduler.submit_job` on and a scheduler that can be run.
  - It is computed on every call, so `--no-submit` and a test override both reach it.
  - Being inside a job is not part of it, since `run --submit` submits from there.
- `scheduler.bin` takes a submit command only, by its own name. The name says which scheduler it is.
  - Any other name was a guess at Slurm. A site's wrapper keeps the scheduler's name.
  - A file that is not here is a warning, not a refusal. A host path can be missing inside a container.
  - Its type still decides what a script is translated for, so a container agrees with the host.
- `config init` does not save the command it finds. The search is fast, and a saved path turns it off after the site moves the scheduler.
- `scheduler.type` names the scheduler, and its submit command is then taken without a check.
  - It is for a wrapper that is slow to answer, a machine with two schedulers, and a container without the scheduler's commands.
  - `config init` does not write it. Two clusters can share a home and have different schedulers.
  - A `scheduler.bin` of another scheduler is refused, since either setting could be the wrong one.

## Whose `qsub` it is

- PBS, LSF, Torque and Grid Engine each have a `qsub`. Only PBS Pro's and OpenPBS's reads `#PBS` directives as they are written here.
- `bsub` is looked for before `qsub`, since LSF ships both.
- `pbs_rstat` beside `qsub` says PBS. Every open PBS release from 14.1.0 to 23.06.06 has it, also in its client package.
- `qconf` beside it says Grid Engine. `SGE_ROOT` does not, since Debian's package does not set it.
- Any other `qsub` is run with `--version`, and only `pbs_version` in the answer is PBS. The exit code says nothing, since Torque exits 0.
- Nothing is saved between commands. The files are found faster than a cache is read, and a cache goes wrong when a site changes its scheduler.

| `qsub --version` of | prints | exit |
|---|---|---|
| OpenPBS 23.06.06, PBS Pro 19.0.0 | `pbs_version = 23.06.06` | 0 |
| Torque 4.2.10 | `Version: 4.2.10` and a commit | 0 |
| LSF 10.1.0.15 | `No command is specified.` | 255 |
| Grid Engine, Debian 12 | `invalid option argument "--version"` | 2 |

## Scheduler commands

- A command stopped at `scheduler.timeout` may be a site's wrapper script. Its child is left to end by itself.
  - Killing the whole process group needs a group of its own, and then Ctrl-C in a terminal no longer reaches the command.

# Slurm

## Directives

- A SLURM directive that changes the CPUs, ranks or nodes a job gets, in a way the geometry cannot hold, leaves the script unparsed.
  - A `--nodelist` longer than `--nodes` is one, since it raises the node count.
- `--mem=0`, `--mem-per-cpu=0` and a time of zero or `UNLIMITED` mean all of it, which no figure can hold. They pass through, and the job then exports no `MEM`.
- `--gpus=N` with no node count and one rank is N GPUs on one node, since one process uses the GPUs of its own node only.
- Several GPU types in one request leave the script unparsed, since a job has one GPU type.

## Job variables

- `SLURM_CPUS_PER_TASK` is per rank.
- Memory is read per CPU before per node. A job with `--mem-per-cpu` can also carry a `SLURM_MEM_PER_NODE` that is not CPUs times per-CPU memory.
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
- Whether `tres-alloc` counts GPUs depends on the site.
  - Where it does not, the request fields are read.
- `sacct -X` zeroes `TotalCPU`, so `sacct` runs without it.
- `squeue` and `sacct` give different exit codes for a job the scheduler ended.
- `scancel --me` is silent and exits 0 for a job of another user.
- One malformed ID makes `scancel` cancel none of the call, so only found IDs are passed.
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

# PBS

- PBS means PBS Pro or OpenPBS. Torque is not supported.

## Job variables

- PBS has no per-rank variable. `NCPUS` and `OMP_NUM_THREADS` are both the first chunk's `ompthreads`, else its `ncpus`, which counts every rank on the node.
  - `NCPUS` is not the exported name, since one name would mean two things.
  - The reader takes `NCPUS`. It is right for one rank per chunk, such as an interactive allocation, and for a chunk that sets `ompthreads`.
  - A run finds `OMP_NUM_THREADS` already set, so it adds nothing.
- PBS Pro sets `PBS_TASKNUM=1` in every job, so it is not read.
- A shell opened with `ssh` on a node of an MPI job is not supported.
- PBS documents no variable with a running job's memory, so a job gives none.

## Select, time and log

- Ranks with no node count are one chunk per rank, with no `place`, so the site's default decides. PBS Pro's own default is `free`. The memory of each chunk is the memory of one rank.
- Ranks that do not divide over the nodes are two chunks.
  - Full nodes take the rounded-up count and one node takes the rest, when that fills the nodes exactly.
  - Otherwise the remainder nodes take one rank more than the others, as SLURM's block layout does.
  - A node left with no rank is dropped.
- A select count is chunks, and a chunk is taken from one vnode. The writer sets no `place=scatter`, so `NNODE` is the chunk count, which a host shared by two chunks makes too high.
- One log for both streams is `-o` with `-j oe`, never `-o` and `-e` on one path, since PBS copies one stream over the other.
- PBS Pro has no working directory directive, so the job script changes into it. `#PBS -d` is TORQUE's, and `qsub` rejects it.
- A select with several `+` chunks is accepted only when it is consistent. Otherwise it is rejected: no spec is built, and `run` refuses to submit the script.
  - CPUs per rank are the same in every chunk, and `ncpus` divides by `mpiprocs`.
  - Memory is the same per CPU in every chunk, or the same per node in every chunk, or absent from all of them. Memory in some chunks only is rejected.
- A select resource outside `ncpus`, `mpiprocs`, `ompthreads`, `mem` and `ngpus` is kept as written, in the same order, and written into every chunk.
  - Site resources such as `gpu_id` or a GPU model mean nothing to another scheduler, so only PBS writes them.
  - Chunks that differ in them, or a part that is not `key=value`, leave the script unparsed.
- `ompthreads` is the CPUs per rank, written in every chunk with more than one rank.
  - A read value that differs has no field in the spec, so the script is unparsed.
  - A script that wants other thread counts sets `OMP_NUM_THREADS` in its body.
- A PBS time is `[[HH:]MM:]SS`, so a bare number is seconds and `1:30` is a minute and a half.

## MPI

- PBS ships its own `mpiexec` and adds its directory to every `PATH`. It only starts another `mpiexec`, and a job without one fails.
  - So it is not taken as the host's MPI, and the real one is called directly.

## Arrays

- PBS Pro 19.0.0 refuses a limit, `-J 1-5%2`, and OpenPBS 23.06.06 takes and obeys it. The first version with it is not known.
  - The version is not checked. `qsub` refuses with `illegal -J value`, and the error names the limit.
  - `qsub` says the same for a wrong range, so the limit is named only when the range is right without it. Any other refusal is shown in PBS's words.
  - The limit is never dropped, since the user set it to protect something.
- Both refuse a range of one task, `-J 1-1`. An `--array` file of one line is submitted as a plain job.
- `PBS_JOBID` is the ID of the task, `7[2].server`. `PBS_ARRAY_ID` is the array's, `7[].server`, the ID `qsub` printed.

## Dependencies

- `qsub` exits 0 for a job that waits for an ended one, so its answer says nothing.
  - With no job history, both versions drop the new job without a message.
  - With history, PBS Pro 19.0.0 holds it for ever, even when the first job succeeded. OpenPBS 23.06.06 runs it.
- So the state of each job is read before `qsub`. A dependency that is already met is not written, and one that can never be met is refused.
- An ID with no record is refused, `afterany` included. The job may have ended, or the ID may be wrong.
- A job that ends between the check and `qsub` is still lost with no history. Nothing in PBS closes that gap.

## Jobs and cancel

- Measured on PBS Pro 19.0.0 and OpenPBS 23.06.06:
  - `qstat -f` exits 153 with `Unknown Job Id` for an ID with no record. With no job history, that is every ended job.
  - It exits 35 with `Job has finished` for an ended job in the history. `qstat -x -f` then has its `Exit_status`.
  - It exits 255 with `cannot connect to server` when the server is stopped.
  - `qstat -x` with no job history exits 0 and prints nothing on stdout, for a running job too. So `qstat -f` is asked first.
  - `qdel` uses the same codes and words for a job that is gone. A stopped server is exit 111 or 162, by version.
- A job is taken as gone on the exit status and the words together, since a site can wrap `qstat`.
- `substate` 91 is a deleted job. Its `Exit_status` is 271, which PBS Pro 19.0.0 also gives a job over its time or memory.
- A job that never ran has no `Exit_status`. One dropped since its dependency failed has `substate` 92, the same as a success.

## Queues

- Nodes are read with `pbsnodes -av`. With `-a`, the vnodes of a host are one record that has `<various>` where they differ.
- The vnodes of a host add up, since one chunk of a job can span them.
- The queues, the nodes and the server are read as JSON, one call each, at the same time. `qstat` of OpenPBS 23.06.06 takes 0.2 seconds whatever it reads.
- A queue's own `resources_max` replaces the server's, even when it is the larger one.
- `resources_max.ncpus` and `.mem` are for one job, so they are not read as the size of a node.
- A site ties a queue to nodes by `queue` on the node, or by a resource of its own in the queue's `default_chunk`.
- A queue that only some users, groups or hosts may use is shown as any other. Whether this user is one of them is the server's to say.
- A node with no `queue` serves every queue that has no node of its own, and one that names a queue serves only that queue. Jobs were run in both cases.
- A queue that is not enabled refuses jobs, and one that is not started takes them and runs none. Both are down for `partitions`.

## Excluded nodes

- PBS has no directive for it, so a PBS submit with any list set is refused.

# LSF

## Job variables

- No CPUs are read from an LSF job. Its slot count does not tell one rank with 4 CPUs from 4 ranks with one.
- LSF documents no variable with a running job's memory, so a job gives none. `LSB_CG_MEMLIMIT` is a limit, and only with `-M`.

## Arrays

- The limit follows the index list: `-J "name[1-5]%2"`. Inside the brackets it is refused as a bad job name.

## Time

- LSF `-W` takes minutes and `HH:MM`, so LSF and PBS have separate time parsers.
- A time is rounded up to a minute. LSF ends a job of `-W 00:00` at once.

## Memory

- `rusage[mem=X]` is a reservation, and it is the memory source when parsing.
- A plain X is for each host by default, and for each task where `lsb.params` has `RESOURCE_RESERVE_PER_TASK=Y`. Measured on 10.1.0.15.
  - The site is asked with `bparams -a`, for reading a script and for writing one.
  - The value is written plain, in the site's terms. 10.1.0.15 takes `/task` and `/host` and reserves as the site's setting says.
  - Ranks without a `span` are the exception. Their number on a host is not known, so a per-host site gets `/task`.
    - Where LSF does not act on `/task`, a host with several of these ranks reserves the memory of one.
- `-M` is a limit, not a request. It is never read as memory.
- `-M` is written only when the site enforces memory, which `lsf.conf` says and the environment of a user does not.
  - The limit is 10% over the request.
  - `-M` counts for each task, and the cgroup of a host holds the sum. `LSB_JOB_MEMLIMIT` makes it the whole job's.
  - A script's own `-M` is kept. The computed one could come from the default memory, below what the script allows itself.

## Status

- `bjobs` for a job LSF has no record of prints `Job <7> is not found` and exits 0, or 255 when it was asked for several. So the words are read, not the exit status.
- LSF forgets an ended job after `CLEAN_PERIOD`, one hour by default. It is then `notfound`.

## Cluster limits

- Hosts and GPUs come from `lshosts`, not `bhosts`.
- The maximum time is the `RUNLIMIT` under a queue's maximum limits. Its default limits bind only a job that asks for no time.
- `MEMLIMIT` is for a task and `TASKLIMIT` for a job, so neither is a queue's CPUs or memory per node.

## Excluded nodes

- A list is written as `-R "select[hname!='node']"`. `-m` has no form that leaves a host out: 10.1.0.15 refuses `all ~node`.
- A script that names its hosts with `-m` is not narrowed by the config list. The job's own list still applies to it.

## Running inside a job

- `blaunch` works only inside an LSF job.

# HTCondor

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
  - `condor_status` exits 1 with its own message when the collector is stopped.

## Job variables

- HTCondor sets no variable with the request. The reader takes `CpusProvisioned`, `MemoryProvisioned` and `GpusProvisioned` from the job ad, what the slot gave.
- `CUDA_VISIBLE_DEVICES=10000` is set in a job without GPUs, to hide them. The GPU count is never read from that variable.

# To verify

What the code assumes and no run has shown. Check each on the real scheduler, then move the result to that scheduler's section.

## PBS

- Where `qsub` prints a site's note for a job it accepts. A server hook cannot print one, so it needs a site with a wrapper or a `qsub` plugin.
- The first PBS version that takes `-J 1-5%2`.

## LSF

- GPUs: the rows of `lshosts -gpu -w` and a job with `-gpu`. Not checked on a real GPU cluster. The rows are read as in a sample IBM published.
- `bjobs` and `bkill` with the server unreachable. Record the exit code and the text.
- A site with `LSB_JOB_MEMLIMIT` or `LSB_MEMLIMIT_ENFORCE`. Only the cgroup limit of `LSB_RESOURCE_ENFORCE` was seen to end a job.
