---
title: HTCondor
description: Use headers or a submit file, from a first job to pipelines and MPI.
---

HTCondor reads what a job needs from a **submit file**, a `.sub` file beside the script. With CondaTainer you can write it in the script instead, or use a submit file you already have. This page goes from a first script to the parts that are particular to HTCondor.

:::note
Support for HTCondor is experimental: it was tested on a small test cluster only. Please report problems on [GitHub](https://github.com/condatainer/condatainer/issues).
:::

## Write and submit a script

This script asks for 8 CPUs, 8 GiB of memory and 1 hour, and names its overlays:

```bash title="quant.sh"
#!/bin/bash
#NCPU: 8
#MEM: 8G
#TIME: 1h

#DEP: salmon/2.7.0
#DEP: grch38/salmon/2.7.0/gencode47-k31

salmon quant -i "$SALMON_INDEX_DIR" -l A -p "$NCPU" \
  -1 "$1"_R1.fq.gz -2 "$1"_R2.fq.gz -o quant/"$1"
```

Submit it with `run`, and give the arguments of the script after its name. CondaTainer writes the submit file for you:

```bash
condatainer run quant.sh sample1
```

Submit on the login node: a machine that only runs jobs says `Can't find address of local schedd`. Keep the script, the overlays and the data on a disk that every machine of the cluster shares, since CondaTainer does not use HTCondor's own file copying.

[Scheduler](../guides/scheduler.mdx) shows what else works the same on every cluster, such as job arrays and following your jobs.

## Use your own submit file

Leave out the `#NCPU:`, `#MEM:` and `#TIME:` headers, and give `run` the submit file in place of the script:

```text title="quant.sub"
executable     = quant.sh
request_cpus   = 8
request_memory = 8GB
+MaxRuntime    = 3600
queue
```

```bash
condatainer run quant.sub sample1
```

The resources come from `quant.sub`, and the overlays from the `#DEP:` lines of `quant.sh`. Other lines, such as `requirements`, are passed on as written. `arguments`, and a number after `queue`, are ignored.

## Job settings

Each line of a submit file has a header for the script. A `run` flag replaces either for one run:

| Resource | Submit file | Header in the script | `run` flag |
|---|---|---|---|
| CPUs | `request_cpus = 4` | `#NCPU: 4` | `-c 4` |
| Memory | `request_memory = 8GB` | `#MEM: 8G` | `-m 8G` |
| Time | `+MaxRuntime = 3600` (seconds) | `#TIME: 1h` | `-t 1h` |
| GPUs | `request_gpus = 2` | `#GPU: 2` | `-g 2` |
| Accounting group | `accounting_group = lab` | `#PARTITION: lab` | `-p lab` |
| Job name | | `#NAME: quant` | `-n quant` |
| Stdout | `output = quant.log` | `#OUTPUT: quant.log` | `-o quant.log` |
| Stderr | `error = quant.err` | `#ERROR: quant.err` | `-e quant.err` |

## Set the time limit

`+MaxRuntime` is the time in seconds. Your site can have a line of its own for it, such as `+JobFlavour`. CondaTainer passes that line on, and then sets no limit itself.

## Ask for a GPU type

`request_gpus` is only a number, so `-g a100:2` asks for 2 GPUs of any type, with a warning. To ask for a type, add a `require_gpus` line, as your site describes it.

## Many samples and pipelines

For many samples, `--array` takes the place of `queue 10`. See [Job arrays](../guides/scheduler.mdx#job-arrays).

For a pipeline, submit the next step when the one before has finished. HTCondor cannot make a job wait for an earlier one, so `--afterok`, `--afternotok` and `--afterany` do not work.

## A job that never starts

A job that asks for more than any machine has waits forever. This HTCondor command shows which request no machine meets:

```bash
condor_q -better-analyze 1234
```

## MPI

A job on HTCondor runs on one machine, as one process. You can still use the CPUs of that machine for MPI. Ask for them with `#NCPU:`, and start `mpiexec` in the script, from an overlay that has MPI:

```bash title="hello.sh"
#!/bin/bash
#NCPU: 4
#MEM: 8G
#TIME: 1h

#DEP: env.img

mpiexec -n "$NCPU" python hello.py
```

Here `#MEM:` is the memory of all the ranks together.

## When a script is refused

CondaTainer writes the job itself, so it has to understand every line that sets CPUs, memory, GPUs or ranks. A few it cannot read. `run` then submits nothing and names the line. Change it as shown here:

| Line | Write instead |
|---|---|
| `universe = parallel`, `#NRANK:` above 1 | One machine. See [MPI](#mpi) |
| `request_cpus = $(n)`, or another macro or expression in a resource line | A plain number, such as `request_cpus = 8` |
| `--afterok`, `--afternotok`, `--afterany` | See [Many samples and pipelines](#many-samples-and-pipelines) |

To check a script without submitting it, add `--dry-run`:

```bash
condatainer run --dry-run quant.sh sample1
```

HTCondor can also refuse a job, for example when it asks for more than your site allows. `run` then shows its message.
