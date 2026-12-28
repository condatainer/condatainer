---
title: Environment Overlay
description: Keep an environment overlay, add packages and other software to it, and freeze it.
---

An environment overlay provides a writable workspace (`env.img`) where you can actively install Conda packages and other software.

Once your environment is complete, you can "freeze" it into a read-only snapshot (`env.sqf`).

If both files exist, they act as a **pair**: loading the `.img` automatically loads the underlying `.sqf` with it.

:::note
If you already have a fixed list of Conda packages, use `condatainer create` directly. See [create overlay from Conda packages](overlays.md#from-a-group-of-conda-packages).
:::

## Create

To create a new writable environment overlay in current directory:

```bash
condatainer overlay create                       # a default 10GiB env.img
condatainer overlay create -s 20G                # with 20GiB
condatainer overlay create -- python=3.12 numpy  # with packages installed
condatainer overlay create -f environment.yml    # using a Conda env file
```

:::tip
Reading and writing a writable layer is slower than host fast storage. If you know the packages beforehand, give them when you create it: `overlay create -- <packages>`.
:::

### Size and Files

```bash
condatainer inspect env.img                         # Size, disk and inode usage, owner, packages
condatainer overlay resize env.img -s 30G           # Grow or shrink
condatainer overlay create big.img -s 40G -p large  # Few, large files
condatainer overlay create tmp.img -s 20G --sparse  # Take disk space only as it fills
```

- `-s` takes a size such as `20G` or `512M`. A plain number is in GiB, and [Memory and Time Values](scheduler.mdx#memory-and-time-values) lists every form.
- `--sparse` does not allocate the whole size in advance. The file takes disk space only as it fills.
- `overlay resize` cannot make an overlay smaller than the files in it.
- An overlay can hold a limited number of files. A file or directory uses one **inode**, and a larger overlay has more of them. `-p` picks, when you create the overlay, how many it gets for its size:

| Profile | Use |
|---|---|
| `small` | Many small files, such as Conda and Python packages. |
| `balanced` (default) | General use. |
| `large` | Few large files, such as genomes and databases. |

## Make Modifications

### Add Conda packages

To modify your environment, start an interactive shell. The `e` command automatically loads the `env.img` found in your current directory in writable mode:

```bash
condatainer e
# Shorthand for: condatainer exec -o env.img -w
```

Inside the container, use `mm` to manage Conda packages:

```bash
mm install r-base=4.4 r-tidyverse   # Install new packages
mm install cuda-nvcc -c nvidia      # Install from a specific channel
mm install -f environment.yml       # Install the packages listed in a Conda env file
mm search samtools                  # Look for a package and its versions
mm list                             # List installed packages
mm remove r-tidyverse               # Remove a package
mm update --all                     # Update all installed packages
mm pin add r-base                   # Keep r-base at its installed version
```

- `mm` is short for `condatainer env`. In zsh and fish, it needs `condatainer shell init`, run once on the host.
- The channels of the first install are saved for later ones. After that, `-c` counts for one install only. To keep a channel, add it with `mm channels append <channel>`.

### Install R packages

You can also use your writable environment to change the files of an OS overlay, such as when you install R packages:

```bash
condatainer e r/4.4.3 r-build-essential env.img -- R
```

This opens an interactive R terminal where you can install packages directly into the environment overlay:

```r
.libPaths() # Verify the package installation path
# [1] "/opt/R/4.4.3/lib/R/library" (in the environment overlay)
install.packages("pak")
library(pak)
```

### Set environment variables

Some software ecosystems rely on environment variables to determine where packages are installed (e.g., `GOPATH` for Go). You can permanently bind variables to your overlay by creating an `.env` file right next to it:

```bash title="env.img.env"
GOPATH=/ext3/go   ## Path where Go packages will be stored
```

- A value is plain text, so any path inside the container works. `$ENV_VAR` and `~` are not expanded.
- A value can hold spaces. Put it in single or double quotes when it contains `##`, or starts or ends with a space.
- Text after `##` is treated as a note and will be displayed when the container starts.
- When you freeze the environment later, these variables are permanently baked into `env.sqf`.
- `PATH` cannot be set this way. CondaTainer ignores a `PATH` line with a warning, and `overlay freeze` stops until you remove the line. Put tools in the overlay's `bin/` instead.

```bash
# In container
go env GOPATH
go install honnef.co/go/tools/cmd/staticcheck@latest
go install golang.org/x/tools/cmd/deadcode@latest
```

A quoted value keeps its `##` and its spaces:

```bash title="env.img.env"
GREETING=hello world
MOTD="say ## hi"      ## This note is not part of the value
PADDED=" two spaces around "
```

## Writable vs. Read-Only Modes

An `env.img` file can be opened in two different modes:

| Mode | Use Case | Commands |
|---|---|---|
| **Writable** | Exclusive access (only one container can use it at a time) | `e`, `exec -w`, `run -w` |
| **Read-only** | Shared access (multiple containers at the same time) | `exec`, `run`, `e -r` |

- If a container opens the overlay in writable mode, no other container can use it until the first one exits.
- If the overlay is currently in use by read-only containers, it cannot be opened in writable mode.

## Check and Repair

```bash
condatainer overlay check env.img            # Check, and make safe repairs
condatainer overlay check env.img -f         # Check everything, even if it is marked clean
condatainer overlay check env.img --repair   # Repair every error, which can lose files
```

- Close every container that uses the overlay first.
- An overlay is marked clean when its last container closed it properly. The plain check trusts that mark.
- Use `--repair` only when the check asks for it, and copy the overlay first.

See [Environment Overlay Issues](../troubleshooting/environment_overlay.md#not-shut-down-cleanly) for an overlay that was not shut down cleanly.

## Run with it

`exec` uses the environment read-only by default:

```bash
condatainer exec -o env.img python src/train.py
condatainer exec -o r/4.4.3 -o r-build-essential -o env.img Rscript src/script.R
```

In a script run with `condatainer run`, declare it like any other overlay:

```bash title="src/run_r.sh"
#!/bin/bash
#DEP: r/4.4.3
#DEP: r-build-essential
#DEP: env.img

Rscript src/script.R
```

Then execute it:

```bash
condatainer run src/run_r.sh
```

## Export the Conda Environment

```bash
condatainer overlay export env.img                 # environment.yml on standard output
condatainer overlay export env.img -p env          # Write env.yml
condatainer overlay export env.img --from-history  # Only the packages you asked for
condatainer overlay export env.img -e              # Explicit spec, an exact list for create -f
```

:::caution[Conda packages only]
The export lists Conda packages and nothing else. It does not include R packages installed with `install.packages`, files you copied in, or anything installed another way.

If the environment holds anything other than Conda packages, [freeze](#freeze) it and push the `env.sqf` instead. See [Publish to a Registry](project.mdx#publish-to-a-registry).
:::

## Freeze

Freezing packs the contents of `env.img` into an immutable, highly-compressed `env.sqf` snapshot.

```bash
condatainer overlay freeze env.img   # Creates env.sqf and removes env.img
```

- After freezing, commands like `e` will automatically use the new read-only file.
- **Important:** An `env.sqf` cannot be rebuilt from a recipe, so keep a copy.

To keep the old `env.img` instead of removing it, give `--backup` a path:

```bash
condatainer overlay freeze env.img --backup backup/v1  # Keeps it as backup/v1.img
```

- A path with no extension keeps the ending of the original. A missing folder is created.
- If `env.img` sat on top of an older `env.sqf`, that snapshot is kept as `backup/v1.sqf`.

To write the snapshot somewhere else and leave `env.img` where it is, give a second path:

```bash
condatainer overlay freeze env.img snapshots/v1.sqf
```

- The folder must exist.
- A write-protected `env.img` is never removed or moved, so it can only be frozen this way.

### Add packages after freezing

To add packages afterwards, create a new `env.img` beside it:

```bash
condatainer overlay create   # Creates an empty env.img
# ├── env.img  (writable, captures new changes)
# └── env.sqf  (read-only, contains previous packages)
```

To install Conda packages in the same step, list them after `--`:

```bash
condatainer overlay create -- numpy   # env.img on top of env.sqf, with numpy
```

The install reads the packages in `env.sqf`, so a package already there, such as Python, is kept and not installed again. Only the new ones go into the `env.img`.

The new `env.img` and the `env.sqf` snapshot now act as a pair:

- Using the `.img` also loads the `.sqf` underneath.
- Any new packages you install will land in the `.img`.

For example, installing a new R package:

```bash
# Automatically loads the base env.sqf underneath env.img
condatainer e r/4.4.3 r-build-essential env.img -- R --slave -e '
pak::pak("tidyverse")
library(tidyverse)
'
```

When you are finished, freeze the environment again. CondaTainer will merge the new `.img` into the existing `.sqf`:

```bash
condatainer overlay freeze env.img
```

### Remove a variable the snapshot sets

The snapshot can carry environment variables, and an `env.img` on top of it loads them too. To drop one, add an `unset` line to the `.env` next to the `.img`:

```bash title="env.img.env"
unset GOPATH
```

- The variable is unset when using the `.img` with the snapshot. The `env.sqf` itself does not change.
- When you freeze, the new `env.sqf` leaves the variable out.

## Advanced

### Group Use

When sharing a writable environment among multiple users, file ownership rules determine who can make changes.

A writable `.img` overlay consists of two internal directories:
- **`upper`**: All file changes (installations, edits, deletions) land here.
- **`work`**: A scratch space used by the kernel to apply changes.

**File Ownership:** The `upper` directory belongs to the User ID (UID) of the person who created it.
- Normally, you retain your own UID inside the container, meaning you own the files you create.
- If you use the `--fakeroot` flag, you appear as `root` (UID 0) inside the container. And the `upper`/`work` need to be owned by `root`
- An overlay whose files are owned by `root` is opened with fakeroot automatically.
- An overlay whose files are owned by another user ID will not open. Fix it with `overlay chown`. See [Fix Ownership](#fix-ownership).

**Why `.sqf` is different:**
When CondaTainer creates a read-only `.sqf` file, it stores every file internally as owned by `root` (UID 0 / GID 0). During running, Apptainer will call `squashfuse_ll`, which maps these files to the user running the container.

**Best Practice for Sharing:**
To safely share an environment with a team, freeze the base environment into a shared `env.sqf`, and let each member create their own personal `env-<user>.img` on top of it:

```bash
# 1. One person builds and freezes the base environment
condatainer overlay freeze env.img

# 2. Make the frozen snapshot readable by the group
chgrp xxxlab env.sqf
chmod g+r env.sqf

# 3. Each team member creates their own writable layer
condatainer overlay create env-$USER.img

# 4. Starting the shell with user's img + shared sqf
condatainer e
```

- Everyone shares the same base read-only software without ownership conflicts.
- `env-<user>.img` will pair with `env.sqf`.
- If `.img` is missing, `condatainer e` will load the shared `env.sqf`.
- `condatainer e env.sqf` opens that snapshot alone, read-only.

### Fix Ownership

An environment overlay whose files are owned by another user ID will not open. `overlay chown` changes the owner without mounting:

```bash
condatainer overlay chown env.img                       # Everything owned by you
condatainer overlay chown env.img --root                # Owned by root, for --fakeroot
condatainer overlay chown env.img -u 1001 -g 1001       # A specific owner
condatainer overlay chown env.img -p /cnt_env -p /data  # Only these paths inside the overlay
```

### Make a Standalone Copy

To change a snapshot, add an `env.img` on top of it, as in [Add packages after freezing](#add-packages-after-freezing).

`overlay unfreeze` instead copies the whole snapshot into one writable `.img` that works without it:

```bash
condatainer overlay unfreeze env.sqf dev.img
```

- `env.sqf` does not change.
- Give the copy a name other than `env.img`, because `env.img` would load `env.sqf` underneath it again.
- The variables in the snapshot are written to `dev.img.env`.
