---
title: Slurm
description: Use scripts with SBATCH lines, from a first job to GPUs and MPI.
---

`condatainer run` reads the `#SBATCH` lines of a script, so a script you already have for Slurm needs only its `#DEP:` lines. This page goes from a first script to the parts that are particular to Slurm.

## Write and submit a script

This script asks for 8 CPUs, 8 GB of memory and 1 hour, and names its overlays:

```bash title="quant.sh"
#!/bin/bash
#SBATCH --cpus-per-task=8
#SBATCH --mem=8G
#SBATCH --time=1:00:00

#DEP: salmon/2.7.0
#DEP: grch38/salmon/2.7.0/gencode47-k31

salmon quant -i "$SALMON_INDEX_DIR" -l A -p "$NCPU" \
  -1 "$1"_R1.fq.gz -2 "$1"_R2.fq.gz -o quant/"$1"
```

Submit it with `run`, in place of `sbatch`, and give the arguments of the script after its name:

```bash
condatainer run quant.sh sample1
```

`$NCPU` in the script is the number of CPUs it asked for. [Scheduler](../guides/scheduler.mdx) shows what else works the same on every cluster, such as job arrays and following your jobs.

## Job settings

A `run` flag replaces the line in the script for one run:

| Resource | Directive | `run` flag |
|---|---|---|
| CPUs | `#SBATCH --cpus-per-task=4` | `-c 4` |
| Memory | `#SBATCH --mem=8G` | `-m 8G` |
| Time | `#SBATCH --time=1:00:00` | `-t 1h` |
| GPUs | `#SBATCH --gpus-per-node=a100:2` | `-g a100:2` |
| Partition | `#SBATCH --partition=gpu` | `-p gpu` |
| Account | `#SBATCH --account=lab` | `-A lab` |
| Job name | `#SBATCH --job-name=quant` | `-n quant` |
| Stdout | `#SBATCH --output=quant.log` | `-o quant.log` |
| Stderr | `#SBATCH --error=quant.err` | `-e quant.err` |

Other lines, such as `#SBATCH --qos=high`, are passed on as written.

## Settings from your shell

An `SBATCH_` variable in your shell, such as `SBATCH_PARTITION`, replaces the line in the script, as with `sbatch`. A `run` flag replaces both.

## Ask for GPUs

`--gpus-per-node=2` asks for 2 GPUs of any type, and `--gpus-per-node=a100:2` for 2 of one type. To see the names of the types on your cluster:

```bash
condatainer scheduler partitions --gpu
```

`--gpus=4` is the number for the whole job. With `--nodes`, it has to divide evenly over the nodes.

## MPI

The processes of an MPI program are called **ranks**. [MPI](mpi.mdx) shows how to write and submit such a script.

| To get | Write |
|---|---|
| 8 ranks on 2 nodes, 4 on each | `--nodes=2 --ntasks-per-node=4` |
| 8 ranks, placed by Slurm | `--ntasks=8` |

**With `--nodes` and `--ntasks`, CondaTainer spreads the ranks evenly over the nodes.** For example, `--nodes=2 --ntasks=7` gives 4 and 3 ranks.

`--cpus-per-task` is the CPUs of each rank.

For memory, use `--mem-per-cpu` when Slurm places the ranks. `--mem` is the memory of a node, so a node with more ranks would have less for each.

## When a script is refused

CondaTainer writes the job itself, so it has to understand every line that sets CPUs, memory, GPUs or ranks. A few it cannot read. `run` then submits nothing and names the line. Change it as shown here:

| Line | Write instead |
|---|---|
| `--ntasks-per-socket`, `--ntasks-per-core`, `--sockets-per-node`, `--cores-per-socket`, `--threads-per-core`, `--gpus-per-socket` | `--ntasks-per-node`, `--cpus-per-task` and `--gpus-per-node` |
| `--distribution`, `--hint`, `--overcommit`, `--mincpus` | Leave it out |
| `--nodes=1-4` | One number, such as `--nodes=4` |
| `--nodelist=n1,n2` without `--nodes` | Add `--nodes=2` |
| `--nodefile` | `--nodelist`, with `--nodes` |
| `--gres=gpu:a100:1,gpu:v100:1` | One GPU type in each job |
| `--gpus=3` with `--nodes=2` | A number that divides over the nodes, or `--gpus-per-node` |
| `#SBATCH hetjob` | One job for each part |

To check a script without submitting it, add `--dry-run`:

```bash
condatainer run --dry-run quant.sh sample1
```

Slurm can also refuse a job, for example when it asks for more than your site allows. `run` then shows its message.
