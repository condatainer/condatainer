---
title: Installation
description: Install CondaTainer for personal use on Linux.
---

## Prerequisites

- **Linux** on amd64 (x86_64) or arm64 (aarch64): RHEL 8, Ubuntu 20.04, Debian 10 or newer, or another distribution as recent.
- **Unprivileged user namespaces**: a kernel feature that lets a normal user run a container without root. Most current HPC systems enable it. On Ubuntu 24.04 and later, see [Running Issues](../troubleshooting/running.md#cannot-create-a-user-namespace).
- **FUSE**: a kernel feature that lets a normal user mount an image file. It needs `/dev/fuse` to be readable and writable by users, which is the usual default.

**NOTE**: Slurm is the primary supported [scheduler](../guides/scheduler.mdx). PBS (PBS Pro or OpenPBS) and LSF support is experimental.

## Install

```bash
curl -fsSL https://install.condatainer.org | bash
```

The script asks where to install and whether to set up your shell. It also downloads Apptainer and the other tools CondaTainer needs, into `libexec`.

:::note
To install for a group or a whole cluster, see [Group install](../deployment/group_install.md) or [Site install](../deployment/site_install.md).
:::

## Verify

Restart your terminal, or run `source ~/.bashrc`. Then list the available [recipes](quick_start.mdx#find-an-overlay-source):

```bash
condatainer search
```

## Set up your shell

If you skipped shell init, or changed shell, run it yourself:

```bash
condatainer shell init # Host only
```

- It supports bash, zsh and fish, and detects the one you are running. Use `--shell` to name another.
- It writes a block marked `# >>> CONDATAINER >>>` to `~/.bashrc` or `~/.zshrc`, or the file `~/.config/fish/conf.d/condatainer.fish` (in `$XDG_CONFIG_HOME/fish/conf.d/` when that is set). Text outside the block is never changed.
- If you use zsh or fish, it sets up bash as well, because containers open bash by default.

## Adjust configurations

CondaTainer needs Apptainer, Micromamba and other tools. They are downloaded into `libexec`. If the download failed, run it again:

```bash
condatainer update --libexec
```

To use the host's Apptainer instead of the one downloaded into `libexec`:

```bash
module load apptainer/1.5
condatainer config set host_apptainer "$(command -v apptainer)"
```

- It must be Apptainer 1.4 or newer.
- Without this setting, CondaTainer uses the Apptainer in `libexec`.

## Update

```bash
condatainer self-update       # Update condatainer itself
condatainer update --libexec  # Update Apptainer, Micromamba and the other tools
```

## Uninstall

1. **Remove the shell setup:**

   ```bash
   condatainer shell remove
   ```

   It deletes the block marked `# >>> CONDATAINER >>>` from your `~/.bashrc` and `~/.zshrc`, and the fish file. Use `--shell` to remove from some only.

2. **Remove the data directories.** Check which exist:

   | Location | Holds |
   |---|---|
   | `<install-dir>/` | The `condatainer` binary, the toolchain and shared overlays. |
   | `$SCRATCH/condatainer/` | Personal overlays, when `$SCRATCH` is set. |
   | `~/.local/share/condatainer/` | Personal overlays (or `$XDG_DATA_HOME/condatainer/`). |

3. **Remove personal config.**  `~/.config/condatainer/` (or `$XDG_CONFIG_HOME/condatainer/`).

4. **Remove state and cache:** `~/.local/state/condatainer/` and `~/.cache/condatainer/` (or under `$XDG_STATE_HOME` and `$XDG_CACHE_HOME`).
