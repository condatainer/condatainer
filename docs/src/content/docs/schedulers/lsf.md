---
title: LSF
description: Use scripts with BSUB lines, from a first job to memory rules and MPI.
---

`condatainer run` reads the `#BSUB` lines of a script, so a script you already have for LSF needs only its `#DEP:` lines. This page goes from a first script to the parts that are particular to LSF.

:::note
Support for LSF is experimental: it was tested on a small test cluster only. Please report problems on [GitHub](https://github.com/condatainer/condatainer/issues).
:::

## Write and submit a script

This script asks for 8 CPUs, 8 GB of memory and 1 hour, and names its overlays:

```bash title="quant.sh"
#!/bin/bash
#BSUB -n 8
#BSUB -R "span[hosts=1] rusage[mem=8GB]"
#BSUB -W 1:00

#DEP: salmon/2.7.0
#DEP: grch38/salmon/2.7.0/gencode47-k31

salmon quant -i "$SALMON_INDEX_DIR" -l A -p "$NCPU" \
  -1 "$1"_R1.fq.gz -2 "$1"_R2.fq.gz -o quant/"$1"
```

Always write `span[hosts=1]` for a script that runs as one process, since it can only use the CPUs of its own node. Without it, LSF can take the CPUs from several nodes, and CondaTainer reads `-n 8` as 8 MPI ranks.

Submit it with `run`, in place of `bsub`, and give the arguments of the script after its name:

```bash
condatainer run quant.sh sample1
```

`$NCPU` in the script is the number of CPUs it asked for. [Scheduler](../guides/scheduler.mdx) shows what else works the same on every cluster, such as job arrays and following your jobs.

## Memory for the job or for each core

`rusage[mem=8GB]` is the memory on each node, but some sites count it for each core instead. This command prints `Y` there:

```bash
bparams -a | grep RESERVE_PER_TASK
```

At such a site, divide the memory by the cores: 8 cores with 8 GB is `rusage[mem=1GB]`.

## Job settings

A `run` flag replaces the line in the script for one run:

| Resource | Directive | `run` flag |
|---|---|---|
| CPUs | `#BSUB -n 4` | `-c 4` |
| Memory | `#BSUB -R "span[hosts=1] rusage[mem=8GB]"` | `-m 8G` |
| Time | `#BSUB -W 1:00` | `-t 1h` |
| GPUs | `#BSUB -gpu "num=2:gmodel=a100"` | `-g a100:2` |
| Queue | `#BSUB -q gpu` | `-p gpu` |
| Project | `#BSUB -P lab` | `-A lab` |
| Job name | `#BSUB -J quant` | `-n quant` |
| Stdout | `#BSUB -o quant.log` | `-o quant.log` |
| Stderr | `#BSUB -e quant.err` | `-e quant.err` |

For a script that runs as one process, `-m` is the memory of the whole job on either kind of site.

## MPI

The processes of an MPI program are called **ranks**. [MPI](mpi.mdx) shows how to write and submit such a script.

| To get | Write |
|---|---|
| 8 ranks on 2 nodes, 4 on each | `-n 8 -R "span[ptile=4]"` |
| 8 ranks, placed by LSF | `-n 8` |

`-n` is the number of ranks, and `affinity[core(2)]` gives each rank 2 CPUs.

### Open MPI without LSF support

An Open MPI that was built without LSF starts every rank on the first node. [Check that every node is used](mpi.mdx#check-that-every-node-is-used) shows how to find out. With Open MPI 4, you can give it the nodes yourself, with a small script that takes the place of `mpiexec`:

1. With the MPI module loaded, find the real `mpiexec`:

   ```bash
   which mpiexec
   ```

2. Save this as `~/mpi-lsf/mpiexec`, with the path from step 1:

   ```bash title="~/mpi-lsf/mpiexec"
   #!/bin/bash
   exec /path/to/openmpi/4.1.5/bin/mpiexec \
     -machinefile "$LSB_DJOB_HOSTFILE" \
     --mca plm_rsh_agent blaunch "$@"
   ```

   LSF sets `$LSB_DJOB_HOSTFILE` in the job to a file with the job's nodes. `blaunch` is LSF's command to start a program on them.

3. Make it executable, put its folder first on your `PATH`, and submit:

   ```bash
   chmod +x ~/mpi-lsf/mpiexec
   export PATH="$HOME/mpi-lsf:$PATH"
   condatainer run hello.py
   ```

## When a script is refused

CondaTainer writes the job itself, so it has to understand every line that sets CPUs, memory, GPUs or ranks. A few it cannot read. `run` then submits nothing and names the line. Change it as shown here:

| Line | Write instead |
|---|---|
| `span[block=4]`, `span[stripe]` | `span[ptile=4]` |
| `-n 4,8` | One number, such as `-n 8` |

To check a script without submitting it, add `--dry-run`:

```bash
condatainer run --dry-run quant.sh sample1
```

LSF can also refuse a job, for example when it asks for more than your site allows. `run` then shows its message.
