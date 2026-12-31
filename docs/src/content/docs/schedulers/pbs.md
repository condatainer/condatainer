---
title: PBS
description: Use scripts with PBS lines, from a first job to GPUs and MPI.
---

`condatainer run` reads the `#PBS` lines of a script, so a script you already have for PBS needs only its `#DEP:` lines. This page goes from a first script to the parts that are particular to PBS.

:::note
Support for PBS is experimental: it was tested on a small test cluster only. Please report problems on [GitHub](https://github.com/condatainer/condatainer/issues).
:::

## Write and submit a script

This script asks for 8 CPUs, 8 GB of memory and 1 hour, and names its overlays:

```bash title="quant.sh"
#!/bin/bash
#PBS -l select=1:ncpus=8:mem=8gb
#PBS -l walltime=1:00:00

#DEP: salmon/2.7.0
#DEP: grch38/salmon/2.7.0/gencode47-k31

salmon quant -i "$SALMON_INDEX_DIR" -l A -p "$NCPU" \
  -1 "$1"_R1.fq.gz -2 "$1"_R2.fq.gz -o quant/"$1"
```

The `select` line asks for one or more **chunks**. A chunk is a set of resources on one node, and its numbers are for the whole chunk.

Submit it with `run`, in place of `qsub`, and give the arguments of the script after its name:

```bash
condatainer run quant.sh sample1
```

`$NCPU` in the script is the number of CPUs it asked for. [Scheduler](../guides/scheduler.mdx) shows what else works the same on every cluster, such as job arrays and following your jobs.

Many PBS clusters do not accept a job from a compute node, with a message such as `Bad UID for job execution`. Submit on the login node.

## Job settings

A `run` flag replaces the line in the script for one run:

| Resource | Directive | `run` flag |
|---|---|---|
| CPUs, memory, GPUs | `#PBS -l select=1:ncpus=4:mem=8gb:ngpus=2` | `-c 4`, `-m 8G`, `-g 2` |
| Time | `#PBS -l walltime=1:00:00` | `-t 1h` |
| Queue | `#PBS -q gpu` | `-p gpu` |
| Account | `#PBS -A lab` | `-A lab` |
| Job name | `#PBS -N quant` | `-n quant` |
| Stdout | `#PBS -o quant.log` | `-o quant.log` |
| Stderr | `#PBS -e quant.err` | `-e quant.err` |

PBS cannot keep a job off a node, so `--exclude-nodes` does not work.

## Ask for a GPU type

Add the resource that your site has for the GPU type to `select`. Its name differs between sites. With `gpu_model`, it looks like this:

```bash
#PBS -l select=1:ncpus=8:mem=8gb:ngpus=2:gpu_model=a100
```

CondaTainer keeps such a resource as written. The type in `-g a100:2` and `#GPU: a100:2` is ignored on PBS, which gets only the number.

## MPI

The processes of an MPI program are called **ranks**. [MPI](mpi.mdx) shows how to write and submit such a script.

| To get | Write |
|---|---|
| 8 ranks on 2 nodes, 4 on each | `select=2:ncpus=4:mpiprocs=4` |
| 8 ranks, placed by PBS | `select=8:ncpus=1` |

`mpiprocs` is the ranks in each chunk, and they share its CPUs. So `ncpus=8:mpiprocs=4` gives each rank 2 CPUs.

**Every chunk needs the same number of ranks, and only the last one can have fewer.** These are 7 ranks with 2 CPUs and 2 GB each:

```bash
#PBS -l select=1:ncpus=8:mpiprocs=4:mem=8gb+1:ncpus=6:mpiprocs=3:mem=6gb
```

**Separate nodes.** Two chunks can land on the same node when both fit there. This line puts each on a node of its own:

```bash
#PBS -l place=scatter
```

## When a script is refused

CondaTainer writes the job itself, so it has to understand every line that sets CPUs, memory, GPUs or ranks. A few it cannot read. `run` then submits nothing and names the line. Change it as shown here:

| Line | Write instead |
|---|---|
| `-l nodes=1:ppn=8` | `-l select=1:ncpus=8` |
| `-l ncpus=8`, `-l mem=8gb` | `-l select=1:ncpus=8:mem=8gb` |
| `ncpus=7:mpiprocs=4` | CPUs that divide over the ranks, such as `ncpus=8:mpiprocs=4` |
| Chunks with `+` that give each rank different CPUs, memory or other resources | The same for every rank |
| Chunks with `+` where one before the last has fewer ranks | Put the smaller chunk last |
| Chunks with `+` and `ngpus` | Chunks that are all the same, such as `select=2:ncpus=4:mpiprocs=4:ngpus=1` |

To check a script without submitting it, add `--dry-run`:

```bash
condatainer run --dry-run quant.sh sample1
```

PBS can also refuse a job, for example when it asks for more than your site allows. `run` then shows its message.
