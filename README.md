# CondaTainer

<div>
<a href="#condatainer"><img src="assets/logo_cnt.svg" height="70" alt="CondaTainer Logo"></a>
</div>

[![Docs](https://img.shields.io/badge/docs-docs.condatainer.org-blue)](https://docs.condatainer.org) [![Go Reference](https://pkg.go.dev/badge/github.com/condatainer/condatainer.svg)](https://pkg.go.dev/github.com/condatainer/condatainer) [![GitHub Release](https://img.shields.io/github/v/release/condatainer/condatainer)](https://github.com/condatainer/condatainer/releases)

**CondaTainer** is a rootless CLI that packages *apps*, *data*, and *Conda environments* into portable images (*overlays*) that run seamlessly on HPC.

- **Modular**: Apps, data and Conda environments as separate overlays that work together.
- **Reproducible**: Pin exact versions per project and share them through OCI registries.
- **Web-App Ready**: Run *RStudio*, *code-server* and *VNC* on compute nodes from a dashboard.
- **NetworkFS Friendly**: Thousands of files become one overlay, staged on node-local disk.
- **Scheduler Native**: Works with HPC schedulers such as Slurm.

> [!NOTE]
> *Slurm* is the primary scheduler, used on real clusters. *PBS*, *LSF* and *HTCondor* are experimental: tested on small Docker clusters only. [Bug reports](https://github.com/condatainer/condatainer/issues) are welcome!
>
> Torque and SGE are currently not supported.

## Installation

```bash
curl -fsSL https://install.condatainer.org | bash
```

The script asks where to install (default `$SCRATCH/condatainer/`, else `$HOME/condatainer/`) and whether to set up your shell. It also downloads Apptainer, Micromamba and the other tools CondaTainer needs.

See [Installation](https://docs.condatainer.org/get_started/installation/) for details, [Group Install](https://docs.condatainer.org/deployment/group_install/) to share one install in a group, or [Site Install](https://docs.condatainer.org/deployment/site_install/) for a whole cluster.

## Quick Start

### Create apps and data

[Find, install and use](https://docs.condatainer.org/get_started/quick_start/) an app or a data set. Each one is an overlay, loaded with `-o`. `create` looks for a name in recipes ([cnt](https://github.com/condatainer/cnt) by default), then in Conda channels:

```bash
condatainer search                         # List available recipes
condatainer create cellranger              # App overlay from cnt, asks for its download link
condatainer create grch38/gtf/gencode/47   # Data overlay from cnt
condatainer create salmon/2.7.0            # App overlay from Conda

condatainer exec -o salmon/2.7.0 salmon --version
```

### Write scripts and submit jobs

Declare what a script needs with `#DEP:`, and its resources with `#NCPU:` and `#MEM:`, then install and run it ([Scheduler](https://docs.condatainer.org/guides/scheduler/)). `#SBATCH`, `#PBS` and `#BSUB` lines work too:

```bash
#!/bin/bash
#NCPU: 8
#MEM: 8G
#DEP: salmon/2.7.0
#DEP: grch38/salmon/2.7.0/gencode47-k31

salmon quant -i "$SALMON_INDEX_DIR" -l A -r reads.fq -p $NCPU -o quants
```

```bash
condatainer create --needed-by script.sh  # Install missing dependencies
condatainer run script.sh                 # Submit it to the scheduler
```

### Launch web apps

Run a web app such as *code-server* on a compute node, and open it in your browser ([Helper](https://docs.condatainer.org/guides/helper/)):

```bash
condatainer helper add code-server     # Add the helper (once)
condatainer helper run code-server     # Submit it as a job
condatainer helper status code-server  # Show its link
```

Or add and start helpers from the web dashboard:

```bash
# Start the dashboard on the login node, and print its link
condatainer server start
```

A cluster can also serve the dashboard to all its users from one web address, behind its own login ([Site Server](https://docs.condatainer.org/deployment/site_server/)).

### Reproduce an analysis anywhere

Run the same analysis later, or on another cluster, in the same environment. A [project](https://docs.condatainer.org/guides/project/) records the exact overlay behind every `#DEP:`, reference data included, in a `cnt-lock/` folder. Commit it to Git with your scripts:

```bash
# Make this folder a project, and pin the exact overlays
condatainer project init
condatainer project lock

# Publish the overlays to your registry
condatainer project registry set ghcr.io/my-lab/analysis
condatainer project registry push
```

Anyone who clones the repository gets the overlays back with one command:

```bash
# Download them, or rebuild them from the locked recipes
condatainer project restore
```

## Acknowledgements

CondaTainer builds on many open-source tools. Their licenses are listed in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).

This project used computational resources provided by

<div>
<a href="https://honghan-lab.com" target="_blank" rel="noopener noreferrer"><img src="assets/logo_hanlab.svg" height="45" alt="Han Lab Logo"></a>
&nbsp;&nbsp;&nbsp;
<a href="https://www.mcmaster.ca" target="_blank" rel="noopener noreferrer"><img src="assets/logo_mcmaster.svg" height="45" alt="McMaster University Logo"></a>
&nbsp;&nbsp;&nbsp;
<a href="https://alliancecan.ca" target="_blank" rel="noopener noreferrer"><img src="assets/logo_alliance.svg" height="40" alt="Digital Research Alliance of Canada Logo"></a>
</div>
