---
title: Job Issues
description: Find out why a script did not become a job, or why a job was refused, waits, is held or failed.
---

This page is for scripts that you submit with [`condatainer run`](../guides/scheduler.mdx). To see your jobs and their state:

```bash
condatainer scheduler jobs          # Your waiting and running jobs
condatainer scheduler jobs 1234     # One job in full, also after it ended
```

| What you see | Section |
|---|---|
| The script runs right away, with no job ID | [The script did not become a job](#the-script-did-not-become-a-job) |
| `run` stops with an error | [The job was refused](#the-job-was-refused) |
| The state is `pending` | [The job keeps waiting](#the-job-keeps-waiting) |
| The state is `held` | [The job is held](#the-job-is-held) |
| The state is `failed` | [The job failed](#the-job-failed) |
| The state is `notfound` | [The job is not found](#the-job-is-not-found) |

## The script did not become a job

`run` submits a script only when the script says what it needs. Add a line such as `#NCPU: 1`, or submit it as it is with the default resources:

```bash
condatainer run --submit quant.sh sample1
```

Inside a job, `run` starts the script in that job. `--submit` starts a new job there too.

## The job was refused

`run` prints the reason, and nothing was submitted. Who refused the job is in the message.

**CondaTainer:** the message names a line of the script, such as `--ntasks-per-socket=2 is not supported`. See what to write instead on the page of your scheduler: [Slurm](../schedulers/slurm.md#when-a-script-is-refused), [PBS](../schedulers/pbs.md#when-a-script-is-refused), [LSF](../schedulers/lsf.md#when-a-script-is-refused) or [HTCondor](../schedulers/htcondor.md#when-a-script-is-refused).

**The scheduler:** the message has the scheduler's own words, such as this one from Slurm:

```text
sbatch: error: invalid partition specified: nope
```

Your site decides what it accepts. Common causes are a wrong partition or account, or more time or memory than allowed. To see the partitions and their limits:

```bash
condatainer scheduler partitions
```

## The job keeps waiting

A `pending` job waits for its turn, which can take long on a busy cluster. `NOTE` shows the reason in the scheduler's own words:

```text
JOBID  NAME   STATE    CPUS    MEM  TIME      NODE  NOTE
1234   quant  pending     8  8192M  01:00:00  -     Resources
1235   align  pending   500  8192M  01:00:00  -     PartitionConfig
```

On Slurm, `Resources` and `Priority` mean that the job starts when there is room. `PartitionConfig` means that the partition cannot run it, here because no node has 500 CPUs. Such a job never starts, so cancel it and ask for less, or for another partition:

```bash
condatainer scheduler cancel 1235
condatainer scheduler partitions
condatainer run -c 16 align.sh sample1
```

On HTCondor, see [A job that never starts](../schedulers/htcondor.md#a-job-that-never-starts).

## The job is held

A `held` job does not start until someone releases it. When you held it yourself, release it with your scheduler's own command:

| Scheduler | Command |
|---|---|
| Slurm | `scontrol release 1234` |
| PBS | `qrls 1234` |
| LSF | `bresume 1234` |
| HTCondor | `condor_release 1234` |

Otherwise the scheduler or an administrator held it. `NOTE` can say why. Fix that first, or ask the administrators.

## The job failed

Look the job up by its ID. `NOTE` shows why it failed:

```bash
condatainer scheduler jobs 1234 1235
```

```text
JOBID  NAME   STATE    CPUS    MEM  TIME      NODE    NOTE
1234   quant  failed      8  8192M  00:12:31  node02  out_of_memory
1235   align  failed      8  8192M  00:00:04  node02  exit 3
```

| `NOTE` | What to do |
|---|---|
| `out_of_memory` | Ask for more memory with `-m`. See [Estimate job memory](../guides/scheduler.mdx#estimate-job-memory). |
| `timeout` | Ask for more time with `-t`. |
| `exit 3`, or another number | A command in the script failed. Read the log of the job for its message. |
| `node_failure`, `preempted` | The node had a problem, or another job took its place. Submit the job again. |

The log is the file that `run` printed when it submitted the job. `scheduler jobs 1234` also shows it, as `stdout`.

## The job is not found

`notfound` means that the scheduler has no record of the ID. Some clusters forget a job soon after it ends. The log of the job is still there, and its last lines show the exit code and the time it took.
