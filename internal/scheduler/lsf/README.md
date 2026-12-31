# internal/scheduler/lsf

## Job variables

- No CPUs are read from an LSF job. Its slot count does not tell one rank with 4 CPUs from 4 ranks with one.
- LSF documents no variable with a running job's memory, so a job gives none. `LSB_CG_MEMLIMIT` is a limit, and only with `-M`.

## Arrays

- The limit follows the index list: `-J "name[1-5]%2"`. Inside the brackets it is refused as a bad job name.

## Time

- LSF `-W` takes minutes and `HH:MM`, so LSF and PBS have separate time parsers.
- A time is rounded up to a minute. LSF ends a job of `-W 00:00` at once.

## Submit

- An `esub` of the site prints its warnings to stderr. Measured on 10.1.0.15.
- `bsub` prints no ID with `BSUB_QUIET=Y` in the environment, so it runs without that variable. Measured on 10.1.0.15.

## Ranks

- A `span` option other than `hosts` and `ptile`, such as `block=2`, leaves the script unparsed. The ranks per host it asks for have no field, and a dropped one would change the job.
- `mpiexec` has to read the hosts from LSF. Measured on 10.1.0.15 with four hosts and MPI in a container:
  - MPICH 4.1 of Rocky Linux does. The ranks of every host were the ones in `LSB_MCPU_HOSTS`, with a node count and without.
  - Open MPI 4.1 of Rocky Linux is built without LSF. It starts every rank on the first host and exits 0.
    - `-machinefile "$LSB_DJOB_HOSTFILE" --mca plm_rsh_agent blaunch` places its ranks right. The file exists only in the job, so a wrapper named `mpiexec` has to add it.

## Memory

- `LSB_MCPU_HOSTS` lists the ranks of each host, such as `n1 8 n2 4`. A rank with `affinity[core(2)]` counts once. Measured on 10.1 with four hosts.
- `rusage[mem=X]` is a reservation, and it is the memory source when parsing.
- A plain X is for each host by default, and for each task where `lsb.params` has `RESOURCE_RESERVE_PER_TASK=Y`. Measured on 10.1.0.15.
  - The site is asked with `bparams -a`, for reading a script and for writing one.
  - The value is written plain, in the site's terms. 10.1.0.15 takes `/task` and `/host` and reserves as the site's setting says.
  - Ranks without a `span` are the exception. Their number on a host is not known, so a per-host site gets `/task`.
    - Where LSF does not act on `/task`, a host with several of these ranks reserves the memory of one.
- `bsub` takes a memory with a fraction, such as `rusage[mem=1.5GB]`, so a script's is read. Measured on 10.1.0.15.
- `-M` is a limit, not a request. It is never read as memory.
- `-M` is written only when the site enforces memory, which `lsf.conf` says and the environment of a user does not.
  - The limit is 10% over the request.
  - `-M` counts for each task, and the cgroup of a host holds the sum. `LSB_JOB_MEMLIMIT` makes it the whole job's.
  - A script's own `-M` is kept. The computed one could come from the default memory, below what the script allows itself.

## GPUs

- GPUs for each rank are `num=N` for each host when every host has the same ranks, and `num=N/task` otherwise.
  - 10.1.0.15 takes `num=1/task` and refuses an unknown word there.

## Jobs and cancel

- One `bjobs -a -o` answers for every ID, waiting, running or ended. Measured on 10.1.0.15:
  - A job with no record is `Job <7> is not found` on stderr, with exit 0 or 255. So the words are read, not the exit status.
  - A field that this release does not know fails the whole call and is named. It is left out and the call is made again.
  - `LSB_DISPLAY_YEAR=Y` in the environment gives times a year and seconds.
  - The delimiter can be a control character. `|` is in a dependency such as `done(1) || ended(2)`.
  - `pend_reason` stays after the job has started, so it is read only while the job waits.
  - `min_req_proc` is the ranks of a job, and `nreq_slot` counts the CPUs of `affinity[core(2)]` too.
  - `combined_resreq` has the request of a job that waits and of one that runs. `effective_resreq` is empty until it runs.
  - `LSB_HMS_TIME_FORMAT=y` prints every time as `01:30:00`. `ABS_RUNLIMIT=N` prints a limit as `10.0/node1`.
  - `LSF_UNIT_FOR_LIMITS` is the unit of the memory in `combined_resreq`, with two decimals. 1.5 GB is `1.50` with `GB`.
  - A new job has no `combined_resreq` for some seconds, and its limit is multiplied by a host's CPU factor. The limit is left out until then.
- `PSUSP` is a held job. `USUSP` is a job its user suspended with `bstop`.
- `bjobs` with the ID of an array has a row for each task, so all of them are read. The first one may have ended.
- `EXIT` is also the state of a job between two runs and of a cancelled one. Only `exit_reason` tells them apart. Measured on 10.1.0.15:
  - `TERM_REQUEUE_OWNER` for about 5 seconds after `brequeue`, for a job and for an array task. The job is pending.
  - `TERM_OWNER` after `bkill`, `TERM_ADMIN` when an admin did it, and `TERM_ORPHAN_SYSTEM` for a job whose parent failed. The job is cancelled.
  - `TERM_EXTERNAL_SIGNAL` for a job that a signal ended. `exit_code` is then the signal.
  - `-` for a job that failed by itself, `TERM_RUNLIMIT` for one over its time and `TERM_MEMLIMIT` for one over its memory.
- `ZOMBI` is a job on a host that LSF cannot reach. It may still run there, so it is not over.
  - `bkill -r` also gave `ZOMBI`, with `TERM_FORCE_OWNER` or `TERM_FORCE_ADMIN`.
- LSF does not say which parent keeps a job waiting. A parent is shown as the failed one only when it is the only one.
- The memory shown is the one of `rusage`, as the site counts it. `-M` is a limit and is not shown.
- `bkill` takes every ID in one call and has a line for each. An ID without a line counts as not cancelled.
- At the time limit LSF sends `USR2` to every process of the job. It is a stop signal, so the log of such a job has its end and a helper records one.
- With the server unreachable `bjobs`, `bkill` and `bqueues` never answer. With `MAX_PEND_JOBS` reached `bsub` tries again every 60 seconds.
  - They are left to wait, and a message names them. Measured on 10.1.0.15.
- LSF forgets an ended job after `CLEAN_PERIOD`, one hour by default. It is then `notfound`.

## Cluster limits

- One listing is five short commands at the same time: `lshosts -w`, `lshosts -gpu -w`, `bhosts -w`, `bqueues -l` and `bparams`. None is repeated for a queue, so 200 queues took 29 ms and 8 took 23 ms. Measured on 10.1.0.15.
  - `lshosts` has the size of a host and its GPUs, and `bhosts` its state and its used slots.
- A queue has the hosts of its `HOSTS` line, and one host can be in many queues. Measured on 10.1.0.15:
  - The words are `all`, `others`, a name, and a name with a preference such as `head+2` or `head!`.
  - A host group ends in `/`, such as `ga/` and `ga/+3`. LSF has already taken out what `~` excludes.
  - A line is never wrapped.
- `bmgroup` runs only when a queue names a group. It runs without `-r`, which took 4 seconds when a host name did not resolve. A group in a group is opened here.
- A queue whose hosts are not known shows no figures. Those of the whole cluster would promise nodes that it does not have.
- A queue is up when it is `Open:Active`. A `Closed` one refuses jobs, and an `Inact` one takes them and does not start them.
- A job goes to the first of the site's default queues that it fits, by the documentation, so the first is marked as the default.
- A host that is `closed_Full` works and has no room. `closed_Adm` and `unavail` count as not working.
- A host that is down reports no CPUs. The one slot that `bhosts` gives it is not its size.
- The maximum time is the `RUNLIMIT` under a queue's maximum limits. Its default limits bind only a job that asks for no time.
- `MEMLIMIT` is for a task and `TASKLIMIT` for a job, so neither is a queue's CPUs or memory per node.

## Excluded nodes

- A list is written as `-R "select[hname!='node']"`. `-m` has no form that leaves a host out: 10.1.0.15 refuses `all ~node`.
- A script that names its hosts with `-m` is not narrowed by the config list. The job's own list still applies to it.

## Running inside a job

- `blaunch` works only inside an LSF job.

## To verify

What the code assumes and no run has shown. Check each on the real scheduler, then move the result to its section.

- GPUs: the rows of `lshosts -gpu -w` and a job with `-gpu`. Not checked on a real GPU cluster. The rows are read as in a sample IBM published.
  - Idle GPUs are not shown. `bhosts -gpu` may give them.
- The GPUs that `num=1/task` gives a job. The hosts tested have none.
- The host states `closed_Excl`, `closed_cu_Excl` and `closed_Busy` read as working. Any other `closed_` state reads as not working.
- A site with more slots than CPUs on a host. The idle CPUs are at most the CPUs.
- Queues of another cluster, such as `all@cluster2`. They show no figures.
- `ZOMBI` reads as running.
- `gpu_num` is shown as the GPUs of a job. It was `-` in every job run here.
- Any other reason that starts with `TERM_REQUEUE_` reads as pending, such as that of an exit code the queue requeues.
- `SSUSP`, a job LSF itself suspended, reads as suspended.
- A site with `LSB_JOB_MEMLIMIT` or `LSB_MEMLIMIT_ENFORCE`. Only the cgroup limit of `LSB_RESOURCE_ENFORCE` was seen to end a job.
