---
title: Helper Issues
description: Fix a helper that failed, cannot be opened, cannot install packages, fails on one node, cannot run scheduler commands, or waits for a scheduler that does not work yet.
---

This page is for [helpers](../guides/helper.mdx), the apps such as code-server and RStudio that you start from the dashboard.

| What you see | Section |
|---|---|
| The helper shows `failed` | [A helper failed](#a-helper-failed) |
| `cannot reach <node>` | [The dashboard cannot reach a helper](#the-dashboard-cannot-reach-a-helper) |
| An extension or a package does not install | [A helper has no internet access](#a-helper-has-no-internet-access) |
| Helpers fail on the same node | [A helper fails on one node](#a-helper-fails-on-one-node) |
| `host-run is off in this container` | [A helper cannot run scheduler commands](#a-helper-cannot-run-scheduler-commands) |
| No job starts at all | [The scheduler does not work yet](#the-scheduler-does-not-work-yet) |

A change to a setting on this page applies to the next helper you start.

## A helper failed

A helper that shows `done` ended normally, for example because its walltime was over. One that shows `failed` had a problem, and the log says why. In the dashboard, open the **History** tab, click the helper, and look at **Messages** and **Job Log**.

| The log says | What to do |
|---|---|
| Out of memory, `oom` or `Killed` | Click **Rerun**, and give it more memory. |
| `timed out`, from code-server | The node's storage was too slow for the app to start. Start it again. If it happens again, [keep off that node](#a-helper-fails-on-one-node). |
| `env.img is currently in use` | Another container has the environment open. See [In use](environment_overlay.md#in-use). |

## The dashboard cannot reach a helper

```text
cannot reach <node>: ...
```

The helper runs, but the dashboard on the login node cannot connect to `<node>`, the compute node it runs on. The rest of the message says what failed.

By default, the dashboard tries SSH first, then the scheduler. The `helper.connect` [setting](../guides/config.md) chooses one way:

```bash
condatainer config set helper.connect scheduler -l user
```

| Value | How the dashboard connects | What it needs |
|---|---|---|
| `auto` (default) | SSH, then the scheduler | One of the two |
| `ssh` | SSH only | SSH from the login node to the compute node, without a password |
| `scheduler` | The scheduler's own command | Slurm, and CondaTainer in a folder that the compute node can read |
| `direct` | Straight to the port of the app | A port on the compute node that the login node can reach |

With `direct`, the app's port is open to the whole network of the cluster, so use it only when the other ways fail.

## A helper has no internet access

On some clusters, the compute nodes that jobs normally go to have no internet access. Then code-server cannot install an extension, and RStudio cannot install a package.

A helper's job also installs what the helper still lacks, so that step fails there too. Install the overlays and the packages on the login node first, with [`create`](../guides/overlays.md) and [`condatainer e`](../guides/environments.md), then start the helper.

**Try another partition first.** A partition is a group of compute nodes, and on some clusters one of them, such as `debug`, has internet access. Your cluster's documentation says which. Write its name in the **Partition** field on the **Start** tab before you click **Start**. A `debug` partition often allows only short jobs, so use it to install what you need, then go back to the normal partition.

**If no partition has internet access,** a [proxy](../guides/proxy.mdx) connects helpers through the login node. Check your cluster's policy on network access first, and ask the support team if you are not sure. Then turn it on:

```bash
condatainer config append scheduler.proxy_per_job helper -l user
```

## A helper fails on one node

One node can have a problem that the others do not, such as very slow storage. Keep your jobs off it:

```bash
condatainer config append scheduler.exclude_nodes <node> -l user
```

- The **History** tab shows the node of each helper. Write the name as your scheduler does.
- This applies to every job that CondaTainer submits, not only to helpers.
- PBS cannot exclude a node, so leave this setting empty there.
- When the node works again, remove it from the list: `condatainer config remove scheduler.exclude_nodes <node> -l user`.

## A helper cannot run scheduler commands

```text
host-run is off in this container; the setting host_run.launch says where it is on
```

In a helper, scheduler commands go through [`host-run`](../guides/host-run.md). Helpers have it by default, so a setting has turned it off. Look at its value and where it comes from:

```bash
condatainer config help host_run.launch
```

The list must contain `helper`, and `none` must not be in it. See [Turn it on for other containers](../guides/host-run.md#turn-it-on-for-other-containers).

## The scheduler does not work yet

On a new cluster, the scheduler can be installed before it runs any jobs, so helpers wait or fail to start. Turn job submission off, and everything runs on the machine you are on, helpers too:

```bash
condatainer config set scheduler.submit_job false -l user
```

When the scheduler works, go back to it:

```bash
condatainer config remove scheduler.submit_job -l user
```
