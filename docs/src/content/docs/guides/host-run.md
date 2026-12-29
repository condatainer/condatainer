---
title: Host Run
description: Run a command on the host from inside a container, such as scheduler commands from a helper, choose the node it runs on, and turn it on for other containers.
---

`condatainer host-run` runs one command on the **host**, the machine that a container runs on, and brings its output back. A program inside a container needs it for two reasons:

- **Some commands are only on the host.** The commands of the scheduler, such as `sbatch` and `squeue` on Slurm, are the usual case.
- **Some of your groups are missing in a container.** Your account on the cluster belongs to groups, such as the one that shares a project folder. A command that needs one of them by name, such as `chgrp mygroup file`, can fail in a container.

[Helpers](helper.mdx) have it from the start, so a terminal in code-server or RStudio can submit and check jobs. Other containers need [one setting](#turn-it-on-for-other-containers).

## Run a command on the host

Put `condatainer host-run` before the command:

```bash
condatainer host-run squeue --me                    # Slurm: your jobs
condatainer host-run sbatch job.sh                  # Slurm: submit a job
condatainer host-run bash -c 'squeue | head -5'     # A pipe on the host
condatainer host-run --stdin sbatch < job.sh        # Send a file as the input
```

- The command starts in the folder you are in, which must also exist on the host.
- It is run directly, without a shell. For a pipe or a redirect on the host, use `bash -c '...'`.
- It reads no input unless you add `--stdin`, which sends up to 1 MiB.
- Ctrl-C stops the command on the host too. If it runs on another node, it may keep running there.

### Work with groups

In a container, `id` shows a group it does not know as `nogroup`. On the host, all your groups are there:

```text
> id
uid=1000(alice) gid=1000(alice) groups=1000(alice),65534(nogroup)
> condatainer host-run id
uid=1000(alice) gid=1000(alice) groups=1000(alice),4020(mygroup)
```

So give a file to a group through `host-run`, and check it there too:

```text
> chgrp mygroup counts.tsv
chgrp: changing group of 'counts.tsv': Invalid argument
> condatainer host-run chgrp mygroup counts.tsv
> ls -l counts.tsv
-rw-rw-r-- 1 alice nogroup 5120 Dec 28 21:56 counts.tsv
> condatainer host-run ls -l counts.tsv
-rw-rw-r-- 1 alice mygroup 5120 Dec 28 21:56 counts.tsv
```

## Choose the node

A command runs on the node that the container is on. In a job, that is a compute node. Where compute nodes may not submit jobs, run the command on the login node with `--on`:

```bash
condatainer host-run --on login sbatch job.sh
condatainer config set host_run.on login -l user    # Make it the default
```

| `--on` | The command runs on |
|---|---|
| `localhost` (default) | The node of the container |
| `login` | The login node that the job was submitted from |
| A node name | That node, by its name or an alias in `~/.ssh/config` |

- `login` works in a job that CondaTainer submitted: a helper, or a script of `run`.
- Another node is reached with `ssh`, which must work without a password.
- The first connection to a node adds its key to `~/.ssh/known_hosts`.

## Turn it on for other containers

The `host_run.launch` [setting](config.md) lists the kinds of containers that have `host-run`. The default is `helper`.

| Value | The container of |
|---|---|
| `helper` | `helper run` |
| `exec` | `exec` and `e` |
| `run` | The script of `run` |
| `none` | Turns it off for all of them |

```bash
condatainer config append host_run.launch run -l user    # Add run, and keep helper
condatainer config set host_run.launch none -l user      # Turn it off
```

:::caution
With `host-run`, any program in the container can run any command on the host as you. Turn it on only for containers whose programs you trust.
:::

- A change applies to containers that start after it.
- The lists of all [layers](config.md#choose-the-layer) are added together, so a group or a site can add to yours. `none` in any layer turns it off for everyone who uses that layer.
- A container started inside another container has no `host-run`.

To turn it on for one run only, put the [environment variable](config.md#override-with-an-environment-variable) of the setting before the command:

```bash
CNT_CONFIG_HOST_RUN_LAUNCH=run condatainer run pipeline.sh
```

If `run` submits the script as a job, use the setting instead. It is read when the job starts, and not every scheduler passes your environment variables to a job.

## Use it in a script

The output of the command comes back as if it ran in the container, so a script can keep it. `--parsable` makes `sbatch` print only the job ID:

```bash
JOB=$(condatainer host-run sbatch --parsable job.sh)
```

`host-run` ends with the exit code of the command: 0 when it succeeded. The code is 127 when the command is not found, and 126 when it cannot be run.

To submit a CondaTainer script from inside a job, use `condatainer run --submit`, which uses `host-run` for you. See [Submit from inside a job](scheduler.mdx#submit-from-inside-a-job).

## If it does not work

| Message | What to do |
|---|---|
| `host-run is off in this container` | Add this kind of container to `host_run.launch`, then start it again. |
| `the host no longer answers host-run` | The program that started the container has ended. Start the container again. |
| `the working directory ... does not exist on the host` | Go to a folder that the host also has, such as one in your project. |
| `command not found` | The command is not on the host's `PATH`. |
| `Host key verification failed.` | The key of the node changed, or `ssh` did not accept a new one. Check it with `ssh <node>` on the host. |
