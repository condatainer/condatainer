---
title: Installation
description: Install CondaTainer for personal use on Linux.
---

## Prerequisites

- **Linux** on amd64 (x86_64) or arm64 (aarch64): RHEL 8, Ubuntu 20.04, Debian 10 or newer, or another distribution as recent.
- **Unprivileged user namespaces**: a kernel feature that lets a normal user run a container without root. Most current HPC systems enable it. On Ubuntu 24.04 and later, see [Running Issues](../troubleshooting/running.md#cannot-create-a-user-namespace).
- **FUSE**: a kernel feature that lets a normal user mount an image file. It needs `/dev/fuse` to be readable and writable by users, which is the usual default.

:::note
Slurm is the primary supported [scheduler](../guides/scheduler.mdx). PBS, LSF and HTCondor support is experimental.
:::

## Install

```bash
curl -fsSL https://install.condatainer.org | bash
```

The script asks:

- **Where to install.** The default is `$SCRATCH/condatainer/`, or `$HOME/condatainer/` when `$SCRATCH` is not set.
- **Whether to set up your shell**, so that you can type `condatainer` in any folder.

It also downloads Apptainer, Micromamba and the other tools CondaTainer needs, into a folder named `libexec` in the install directory. If that download failed, run it again:

```bash
condatainer update --libexec
```

:::note
To install for a group or a whole cluster, see [Group Install](../deployment/group_install.mdx) or [Site Install](../deployment/site_install.md).
:::

## Verify

Open a new terminal. Then list the available [recipes](quick_start.mdx#find-apps-and-data):

```bash
condatainer search
```

If the shell cannot find `condatainer`, [set up your shell](#set-up-your-shell) first.

## Set up your shell

If you skipped the shell setup during the install, or changed shell, run it yourself. Give the full path, with your install directory in place of `<install-dir>`:

```bash
<install-dir>/bin/condatainer shell init
```

- Run it on the host, not inside a container. Then open a new terminal.
- It supports bash, zsh and fish, and detects the one you are running. Use `--shell` to name another.
- It writes a block marked `# >>> CONDATAINER >>>` to `~/.bashrc` or `~/.zshrc`, or the file `~/.config/fish/conf.d/condatainer.fish` (in `$XDG_CONFIG_HOME/fish/conf.d/` when that is set). Text outside the block is never changed.
- If you use zsh or fish, it sets up bash as well, because containers open bash by default.

## Update

```bash
condatainer self-update       # Update condatainer itself
condatainer update --libexec  # Update Apptainer, Micromamba and the other tools
```

Both updates are safe while jobs are running. What is already running keeps the old version, and anything started later uses the new one. Two rare cases can fail:

- **A command or job that starts at the moment the files are replaced** may fail. This takes about a second or less, and the same command works right after.
- **A job that runs through two updates** may fail, because each update keeps only the version it replaces and deletes the one before. Let long jobs finish before you update a second time.

## Uninstall

1. **Remove the shell setup:**

   ```bash
   condatainer shell remove
   ```

   It deletes the block marked `# >>> CONDATAINER >>>` from your `~/.bashrc` and `~/.zshrc`, and the fish file. Use `--shell` to remove from some only.

2. **Remove the data directories.** This deletes the overlays in them. Check which exist:

   | Location | Holds |
   |---|---|
   | `<install-dir>/` | The `condatainer` binary, its tools and the overlays installed there. |
   | `$SCRATCH/condatainer/` | Personal overlays, when `$SCRATCH` is set. |
   | `~/.local/share/condatainer/` | Personal overlays (or `$XDG_DATA_HOME/condatainer/`). |

3. **Remove personal config:** `~/.config/condatainer/` (or `$XDG_CONFIG_HOME/condatainer/`).

4. **Remove state and cache:** `~/.local/state/condatainer/` and `~/.cache/condatainer/` (or under `$XDG_STATE_HOME` and `$XDG_CACHE_HOME`).
