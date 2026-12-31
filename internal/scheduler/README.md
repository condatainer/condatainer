# internal/scheduler

One interface over SLURM, PBS, LSF and HTCondor: submit, parse a script's directives, read the job's resources.

- What was run on a real system:
  - SLURM is the tested target, run on a cluster.
  - HTCondor 26.0.3 was run end to end in a docker container: submit, arrays, chained builds, status, job listing, cancel, partitions and the variables a job gets.
  - PBS Pro 19.0.0 and OpenPBS 23.06.06 were run in docker containers: submit, arrays, dependencies, status, job listing, cancel, partitions and the variables a job gets.
    - A job ran in a container on OpenPBS only, since the PBS Pro image has a glibc older than Apptainer needs.
    - MPI ran on OpenPBS, with MPICH and with Open MPI built for PBS, on one machine and across two.
  - LSF 10.1.0.15 (Community Edition 10.2.0.15) was run in two docker containers: submit, arrays, dependencies, status, job listing, cancel, partitions, chained builds and ranks across two machines.
- What belongs to one scheduler is in the README of its package: `slurm`, `pbs`, `lsf` and `htcondor`.

## Directives

- A script's directives are parsed by whichever scheduler wrote them, then translated to the host.
  - A different script scheduler is a warning, not an error.
- Parsing has two stages.
  - Job control (name, output, partition) is critical, and an error stops it.
  - Resource geometry is best effort.
- **Unparsed.** When geometry cannot be resolved, `run`, builds and restore refuse the script, since there is nothing to regenerate it from.
  - Callers tell the three states apart: no directives, parsed, unparsed.
- A directive that changes the CPUs, ranks or nodes a job gets, in a way the geometry cannot hold, leaves the script unparsed.
  - Passing it through would make the exported `NCPU` and `MEM` wrong.
  - Other directives pass through as written.
- A line may hold several options, and a short option its value joined, as the scheduler reads them.
  - An option that is not read is written before the values CondaTainer writes, which replace it. So an unread form of a resource is lost, not only unknown.
- The part of a line with no field passes through, and the rest is read.
- `RawFlags` keeps every original directive, one option each. Only what is not absorbed goes to `RemainingFlags`.

## States of a job

```text
            hold/release
              +----+
submit --> PENDING ------> RUNNING <--> SUSPENDED
              ^               |
              +--- requeue ---+
                              v
                 success / failed / cancelled
```

- A pending job on hold is `held`. A release makes it `pending` again.

## Stopping a job

- SLURM sends SIGTERM to the job script alone, and kills the rest of the job as soon as the script ends.
  - So the script passes the signal on and waits. `condatainer` can then unmount a writable image and remove its workspace.
  - A helper's job has a trap of its own, since it also records how the run ended.
- A scheduler names its stop signals in its `Kind`. The command always gets TERM, the one signal that every command takes as a stop.

## A job that runs again

- A scheduler can put a job back in the queue under the same ID, so the end of a run is not the end of its job.
- A job between two runs is pending, never failed. A failed job frees its build lock, and another build would start beside it.
- The log keeps every run, where the scheduler allows it. The first run is the one that says why the job stopped.
  - The tasks of an array add to their logs, whose names are used once.
- No generated script says whether its job may run again. That is the site's choice, or the script's own directive.

## Resource priority

- The defaults are the `scheduler.ncpu`, `scheduler.mem` and `scheduler.time` settings.
  - Every parser starts from them, so a script that sets some resources gets the rest from the settings. The time of a submit file is the exception.
- A run takes each resource from the first of these that sets it: job's allocation > flags > script's resources > defaults.
  - The job's allocation counts only in a job with one rank. Flags are ignored there.
  - The job's allocation is the `CNT_JOB_*` exports of the job script, else the scheduler's own variables.
- A build passes its own defaults, and the script layer applies only when it has directives.
  - A script without any gets scheduler defaults filled in, and those must not replace the build's.

## Run and submit

- A script either runs where the process is, or becomes a new job. The two sides have separate rules.
- A run is in place in a container, and in a job without `--submit`. Any other script with resources is submitted, and so is any `--submit`.

Run side.

- The allocation of a job with one rank is the run's resources, and it wins over the script's headers.
  - A run in a job sets them from the job's size every time, so `NCPU` always equals `CNT_JOB_NCPU`.
  - A job that CondaTainer's job script started has the same values already.
  - Outside a job the script and the flags decide, and they set the variables.
  - A job that reports no memory gets `MEM` from the script's `#MEM` or the `scheduler.mem` setting, and a warning says it is a guess.
    - The fallback keeps `MEM` set. A tool that takes `--localmem $MEM_GB` fails without it, and a tool left to its own default may take most of the node.
    - A script whose directives did not parse has no fallback. It gets the job's memory or none.
- A job with more than one rank, an MPI job, is not read.
  - `mpiexec` and the tool place the ranks, and each rank gets the MPI library's variables.
  - The only read of ranks is their count, as a yes or no, from `CNT_JOB_NRANK`.
  - A job started without CondaTainer has no `CNT_JOB_NRANK` and counts as one rank. Its size is the user's to read from the scheduler's own variables.
  - Only an unset `OMP_NUM_THREADS` is filled, from the CPUs of one rank.
- `-c`, `-m`, `-t`, `-g`, `--nrank` and `--nnode` have no effect in a job, since the allocation is fixed.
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
- The files of a run, build or restore job are named `<name>_<YYYYMMDD_HHMMSS>`, and a name that is taken gets `-2`, `-3`, ...
  - A loop of submits puts several in one second, and two builds of one overlay into different folders share a logs folder. A shared name would run one job's script for another.
  - The name is taken by creating the job script only when its path is free, so two processes never take one name.
  - `-N`, not `_N`: an array's per-element logs are `<name>_<index>_<arg>.log`, which `_N` would make ambiguous.
  - A finer timestamp would lengthen every path, and paths have a length cap.
  - The script of a refused build or restore job is removed, since no job is left to remove it.

Both sides.

- The real run and the dry run read one list of refusals, so they never disagree.
  - `--array` needs a submitted job.
  - `--writable` is refused with `--array`, with more than one rank, and in a job with more than one rank, since a writable overlay is locked to one process.
  - Ranks need `mpiexec` on `PATH`. A scheduler can refuse them too.

## Resource headers

- `#NRANK:`, `#NNODE:`, `#NCPU:`, `#MEM:`, `#TIME:` and `#GPU:` ask for resources without naming a scheduler. `scheduler/jobrequest` holds their grammar and the line choice.
- The headers come decoded by the reader of the script's kind, a run script's with the slots bound by the caller. The scheduler never reads them again from the file, so a run and its dry run read one model.
  - A conditional header chooses its line only when the headers are the source of the resources.
  - A script whose directives set resources refuses a conditional header, since ignoring it would hide the condition.
- Only the scheduler knows the directive prefixes. The dashboard asks it whether a recipe's text holds one.
- A helper's resource headers come decoded as `jobrequest.Resources`, one line each. `PlainResources` turns them into the defaults its flags and the dashboard override, since a helper submits no script with them.

## Ranks and nodes

- `#NRANK:` is the ranks of the job, and `#NNODE:` the nodes they are spread over. The CPUs, the memory and the GPUs are for one rank.
  - What a rank gets then does not depend on where it runs, so ranks without `#NNODE:` are placed by the scheduler.
  - There is no header and no flag for ranks per node, since even spreading decides it. A script's own directive keeps its number: 4, 4 and 1 ranks on 3 nodes cannot be worked out from 9 and 3.
- The spec keeps memory and GPUs in the form that was asked for. Each writer turns them into the form its scheduler takes.
- `--nrank` and `--nnode` go together on a script that gives ranks per node. With one alone, the script does not say whether the total or the number per node stays.
  - What a script gives per node stays per node.
- Only a run script reads the two headers. A build and a helper are one rank.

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
  - Ranks with no node count share the memory of a node that the scheduler fills as it likes. The job divides it by the ranks of its fullest node.
    - `mpiexec` passes one `MEM` to every rank, so it has to fit where the ranks are closest together.
  - A program takes its rank and the number of ranks from `mpiexec`. CondaTainer gives it neither.
- `CNT_JOB_*` are for CondaTainer itself. Only a job script sets them, so one pattern covers them all.
- Every job script exports the variables, written by one helper for all four schedulers.
  - It writes the short names and the `CNT_JOB_*` ones. `OMP_NUM_THREADS` is not one of them.
  - A job with no parsed spec exports nothing.
  - One `unset` line of every name comes first, so a memory variable the submitting shell had, and this job leaves out, does not survive.
- Which scheduler can be used and which scheduler's job this is are two questions. `Find` answers the first from the commands on `PATH`, `JobKind` the second from the job's variables.
  - A container in a job, and a compute node at some sites, have no scheduler command. The job's ID and resources are still needed there: a build job knows its own lock by the ID.
- `CurrentJobResources` reads the CPUs, the memory, the GPUs and the rank count. The rank count is `CNT_JOB_NRANK` only.
  - It reads the `CNT_JOB_*` ones first, so a user's own `NCPU` cannot change what is read. Only then does it read the scheduler's own variables.
  - The exports describe the job as submitted. `CNT_JOB_ID` records which job that is, as the value of the scheduler's variable that every job has.
  - A job that a script inside another job submits by hand inherits the other job's exports. They are not read, since `CNT_JOB_ID` differs. Its shell still holds them under the short names until a run sets its own.
  - An `srun` or `mpiexec` step inherits them too, and a step with another shape reads the job's values.
- Each reader works without the `CNT_JOB_*` exports, since a job submitted without CondaTainer has none.
  - A reader reads the variables its scheduler documents. A scheduler that documents none with a running job's memory gives none.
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
- A call runs without the user's defaults for that tool where they reshape the output, with a standard time format.
- Output is read in a form that a job name or a path cannot break: fixed widths, a control character as delimiter, or JSON.
- The answer is stdout alone. A tool that is asked for several IDs can print a line about one of them on stderr in the middle of its document.
- An ID that the user types is matched to the listing in both of its forms, such as `4011` and `4011.pbs`. The scheduler's own form is shown and sent.
- A job that no tool names is `unknown`. It is `notfound` only when the scheduler said so, or when it is another user's.
- A state the map does not know is `unknown`, never a guess.
- `held` and `suspended` are states, not notes on `pending` and `running`.
  - Neither is over. A paused job that counted as over would lose its build lock.
  - A build waits for a suspended job as for a running one. It does not wait for a held one, which starts only when somebody releases it.
- An array has the first state one of its tasks has: running, suspended, pending, held, then how they ended.
- A job ID keeps the scheduler's own text, for the job and for the task. Every scheduler writes a task differently, so only its package reads one.
  - Text that is no ID of the scheduler, such as in a damaged lock, is an error and never `notfound`. That would free the lock.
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

## Dependencies and graphs

- A dependency names a job that exists, by its ID. A graph is a group of jobs known before any of them is submitted.
  - A graph is internal. No command takes one, so `run` submits one job, and `--afterok` stays a dependency.
- `create` and `project restore` hand over a graph, so neither knows how a scheduler links its jobs.
- A scheduler with no dependency can take the linked jobs of a graph in one call, as HTCondor does. They then share one ID.
  - Their scripts are all written first, so one that cannot be written leaves out what waits for it.
- Each ID is reported as soon as its job is taken, since a target's lock must name the job before the next one is submitted.
- A job script is written right before its own submission. One that is never submitted then leaves no file.
- `Submit` refuses a dependency the scheduler cannot express instead of dropping or downgrading it.
- `run` checks before it builds or submits anything, so a refusal leaves nothing half-submitted.

## Running inside a job

- `NodeExec` runs a process on a running job's node, for the dashboard's scheduler connect mode.
- Only SLURM has it, since no other scheduler has a command verified to work from outside the job.

## Packages

```text
scheduler               the host, the settings, who reads a script, tables
  |-- slurm pbs lsf htcondor
  |      |-- directive   the option lines of a script
  |      \-- command     the commands of a scheduler
  \-- jobscript          the script of a job
all of them import model: Kind, Client, jobs, resources, errors
```

- A scheduler's package never imports another scheduler's, so nothing of one leaks into another.
- `model` runs no command and imports no scheduler.
- `jobscript` is below `scheduler`, so a scheduler's own tests can write a whole job script without an import cycle.
- `jobenv` and `jobrequest` import none of these. Packages that `scheduler` depends on use them too.

## Schedulers

- What is known without a cluster is a `Kind`. What runs a scheduler command is a `Client`.
  - A script is read and written on a machine that has no scheduler, so neither may need a `Client`.
  - A `Client` exists only when its submit command was found, so no caller asks whether it is available.
- A reader and a writer of directives get the submit command of this machine as a `Host`, and never look for it themselves.
  - Only LSF needs it, to ask what a plain memory request means at the site.
- A feature that only some schedulers have is an interface of its own (`JobLister`, `NodeExec`), not a method that fails on the others.
- `cmd` asks a field of the `Kind`, such as `MultiRank`, and never compares a scheduler's name. A new scheduler then needs no edit there.
- `kinds` is the one list of schedulers, in search order. A new scheduler is a package with a `Kind`, and one line in that list.
  - `bsub` is looked for before `qsub`, since LSF ships both.
  - `jobenv` keeps its own list, since it may import no other package. A test holds the two together.
- One function writes every job script, and a row supplies only what its scheduler does differently.
  - A fix to the shared text reaches the schedulers that nobody here can run.

## Settings

- The `scheduler.*` keys are declared here, the defaults of a job in `model`, and a key for one scheduler in its package (`scheduler.slurm.emit_mem`).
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

## Scheduler commands

- What a site prints at the submit of a job it takes is shown as it is, on stderr.
  - The lines every job gets are left out by their form, since the text of a site can be anything.
  - `create` and `project restore` submit many jobs, so one text is shown once. The dashboard shows it at each start.
- A command that runs for 10 seconds is named in a message, and is not stopped. `scheduler.timeout` is off by default.
  - A stopped submit may still have submitted the job.
  - A caller with a deadline of its own, such as the dashboard's polls, gets no message.
- A command stopped at `scheduler.timeout` may be a site's wrapper script. Its child is left to end by itself.
  - Killing the whole process group needs a group of its own, and then Ctrl-C in a terminal no longer reaches the command.
