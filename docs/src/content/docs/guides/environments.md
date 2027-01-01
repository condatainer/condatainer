---
title: Environment Overlay
description: Keep a writable environment, add packages to it, and freeze it into a snapshot to share.
---

An environment overlay is for work in progress. It is a writable file, `env.img`, where you install Conda packages and other software while you explore.

When the environment is complete, you **freeze** it into a read-only **snapshot**, `env.sqf`. You can use the snapshot in many jobs at once and share it with your group.

:::note
If you already have a fixed list of Conda packages, use `condatainer create` directly. See [From a group of Conda packages](overlays.md#from-a-group-of-conda-packages).
:::

## Create

Go to your project folder and create the overlay with the packages you know you need:

```bash
condatainer overlay create -- python=3.12 pandas
```

This makes `env.img` in the current directory, with room for 10 GiB. Inside the container, the Conda environment is always at `/cnt_env`, whatever the file is called, and its programs in `/cnt_env/bin` are on the `PATH`.

You can also start from a Conda environment file, start empty, or choose the size:

```bash
condatainer overlay create -f environment.yml  # From a Conda environment file
condatainer overlay create                     # Empty
condatainer overlay create -s 20G              # Empty, with 20 GiB
```

:::tip
Installing many packages is faster when you create the overlay than inside a container later. If you know the packages, give them here.
:::

## Add packages

### Conda packages

Open the environment with `e`. It finds the `env.img` in the current directory and starts a shell where you can change it:

```bash
condatainer e
```

Inside the container, `mm` manages the Conda packages:

```bash
mm install matplotlib seaborn   # Install packages
mm install -f environment.yml   # Install the packages listed in a Conda environment file
mm search samtools              # Look for a package and its versions
mm list                         # List installed packages
mm remove seaborn               # Remove a package
mm update --all                 # Update all installed packages
mm pin add python               # Keep python at its installed version
```

- `mm` is short for `condatainer env`. In zsh and fish, it needs `condatainer shell init`, run once on the host.
- `-c` installs from another channel, as in `mm install cuda-nvcc -c nvidia`. The channels of the first install are saved for later ones. After that, `-c` counts for one install only. To keep a channel, add it with `mm channels append <channel>`.

Type `exit` when you are done. The packages stay in `env.img`.

### Set environment variables

Other tools, such as pip and R, may use packages from your home directory or install them there. Those packages are not part of the environment, so your code can work for you and fail for others. An environment variable tells each tool to use the overlay instead.

Write the variables in a file named after the overlay, with `.env` added. They are set each time the overlay is opened:

```bash title="env.img.env"
#DESC: Python for the airway analysis

# A comment, for people who read this file
PYTHONNOUSERSITE=1

# A note after ##, shown when the container starts
NLTK_DATA=/cnt_env/share/nltk_data   ## Where NLTK keeps its data

# A value with spaces
JAVA_TOOL_OPTIONS=-Xms1g -Xmx8g

# Quotes, when the value contains ## or starts or ends with a space
PLOT_LABEL="batch ## 1"
```

- `#DESC:` describes the environment. `condatainer inspect env.img` shows it.
- `PYTHONNOUSERSITE=1` keeps Python and pip away from the packages in your home directory.
- When you freeze the overlay, its variables and description go into the snapshot. So use paths inside the environment, such as `/cnt_env/share`, which work on any cluster. For reference data, use a [data overlay](overlays.md).
- `~` and `$HOME` are not expanded.
- `PATH` cannot be set here. Put programs in `/cnt_env/bin` instead.

To remove a variable after freezing, see [Remove a variable the snapshot sets](#remove-a-variable-the-snapshot-sets).

The next sections give the line for each tool.

### Python packages with pip

Use `mm` first, and `pip` only for a package that Conda does not have. With `PYTHONNOUSERSITE=1` set as above, open the environment and install it:

```bash
mm install pip
pip install <package>
```

### R packages

How you install R packages depends on where R comes from.

**R from Conda** (`r-base`): use `mm`, not `install.packages`. Conda then keeps the packages compatible with each other, and they are in the list that `overlay export` writes. Most CRAN packages are named `r-<name>`, and Bioconductor packages `bioconductor-<name>`:

```bash
mm install r-base=4.4 r-tidyverse bioconductor-deseq2
mm pin add r-base=4.4   # Later installs keep R at 4.4.x
```

**R from an OS overlay** (`r/4.4.3`): use `install.packages` or `pak`. The packages go into `env.img`. Create the two OS overlays first, R itself and the tools that compile R packages:

```bash
condatainer create r/4.4.3 r-build-essential
```

If your home directory already has an R library (`~/R`), R uses it first. To keep the packages in `env.img`, add this line:

```bash title="env.img.env"
R_LIBS_USER=NULL   ## Do not use the R library in the home directory
```

Then open R with the environment and install packages:

```bash
condatainer e r/4.4.3 r-build-essential env.img -- R
```

```r
install.packages("pak")
pak::pak("tidyverse")
```

:::tip
To install CRAN packages without compiling them, run this in R first. It loads [`p3m-repos.R`](https://github.com/condatainer/cnt/blob/main/assets/helpers/rstudio-server/p3m-repos.R), which points R at prebuilt packages that fit your R version:

```r
source("https://raw.githubusercontent.com/condatainer/cnt/main/assets/helpers/rstudio-server/p3m-repos.R")
```

It lasts for one R session, so run it again when you install more packages later.
:::

To run an R script, load the same overlays:

```bash
condatainer exec -o r/4.4.3 -o r-build-essential -o env.img Rscript src/script.R
```

### Other languages

For Go, Node.js and Rust, these lines keep what you install in `env.img`, and you can run the programs by name:

```bash title="env.img.env"
GOPATH=/ext3/go              ## Go packages
GOBIN=/cnt_env/bin           ## Programs from go install
NPM_CONFIG_PREFIX=/cnt_env   ## Packages from npm install -g
CARGO_INSTALL_ROOT=/cnt_env  ## Programs from cargo install
```

Julia and Perl from Conda already keep their packages in the environment.

## Run with it

Give the environment to `exec` with `-o`, like any other overlay:

```bash
condatainer exec -o env.img python src/train.py
```

In a script, declare it with a `#DEP:` line:

```bash title="src/train.sh"
#!/bin/bash
#DEP: env.img

python src/train.py
```

```bash
condatainer run src/train.sh
```

### Writable and read-only

`e` opened the environment to change it. `exec` and `run` only read it, unless you add `-w`:

| Mode | Who can use it | Commands |
|---|---|---|
| **Writable** | One container at a time | `e`, `exec -w`, `run -w` |
| **Read-only** | Many containers at the same time | `exec`, `run`, `e -r` |

While one container has `env.img` open as writable, no other container can use it. It also cannot be opened as writable while read-only containers use it. So leave the `e` shell before you start your jobs, and wait for them to finish before you open it again.

## Freeze

When the environment has what you need, freeze it:

```bash
condatainer overlay freeze env.img   # Creates env.sqf and removes env.img
```

The snapshot is compressed and read-only, and holds everything that was in `env.img`, not only the Conda packages. Use it the same way, by its new name:

```bash
condatainer exec -o env.sqf python src/train.py
```

In your scripts, change `#DEP: env.img` to `#DEP: env.sqf`.

:::caution
A snapshot cannot be rebuilt from a recipe, so keep a copy. You can also push it to a registry. See [Push the overlays](project.mdx#push-the-overlays).
:::

### Add packages after freezing

To add packages to a frozen environment, create a new `env.img` beside the snapshot:

```bash
condatainer overlay create -- scikit-learn
# ├── env.img  (writable, holds the new packages)
# └── env.sqf  (read-only, holds the earlier packages)
```

The two files are now a **pair**. When you use `env.img`, `env.sqf` is loaded under it, so you see one environment with all the packages. A package that `env.sqf` already holds, such as Python, is not installed again.

Work with the pair as before, with `condatainer e` and `mm`. Then freeze again, which merges both files into a new `env.sqf`:

```bash
condatainer overlay freeze env.img
```

### Share with your group

A snapshot is the way to share an environment. One person maintains it, and everyone else uses the same file, read-only.

The maintainer freezes the environment in a shared folder, and lets the group read it:

```bash
cd /shared/lab/rnaseq
condatainer overlay freeze env.img
chgrp mylab env.sqf
chmod g+r env.sqf
```

Everyone can then use it by its path, in a command or in a script:

```bash
condatainer exec -o /shared/lab/rnaseq/env.sqf python src/train.py
```

```bash
#DEP: /shared/lab/rnaseq/env.sqf
```

When someone needs a new package, the maintainer [adds it](#add-packages-after-freezing) and freezes again, so everyone gets the same update. `env.sqf` can be replaced only while no container is using it.

Some helpers, such as RStudio Server, need a writable environment. To run one in the shared folder, see [Use a helper in a shared folder](#use-a-helper-in-a-shared-folder).

### Export the Conda environment

Freezing is the reliable way to keep an environment, because the snapshot holds the files themselves. `overlay export` writes only a list of the packages, for reading or for use with Conda elsewhere:

```bash
condatainer overlay export env.img                 # Print an environment.yml
condatainer overlay export env.img -p env          # Write env.yml
condatainer overlay export env.img --from-history  # Only the packages you asked for
condatainer overlay export env.img -e              # The exact list of package files, for create -f
```

It also works with a snapshot, `env.sqf`, and with an overlay built from Conda packages, such as `salmon/2.7.0`.

Building from a list later can fail or give different packages, for example when a version is no longer available.

Both lists have the packages from Conda and from `pip`. Everything else is left out, such as R packages from `install.packages` and programs from Go, npm or cargo.

To build an overlay from the exact list:

```bash
condatainer overlay export env.img -e -p rnaseq  # Write rnaseq.txt
condatainer create -f rnaseq.txt                 # Build rnaseq.sqf
```

When the list has `pip` packages, only `condatainer` can read it. For `conda` or `micromamba`, use the `environment.yml`. See [The list behind the identity](identity.md#the-list-behind-the-identity).

## Maintain the overlay

### Size and files

```bash
condatainer inspect env.img                         # Size, space and files used, owner, packages
condatainer overlay resize env.img -s 30G           # Grow or shrink
condatainer overlay create tmp.img -s 20G --sparse  # Take disk space only as it fills
condatainer overlay create big.img -s 40G -p large  # For a few large files
```

- `-s` takes a size such as `20G` or `512M`. A plain number is in GiB, and [Memory and Time Values](scheduler.mdx#memory-and-time-values) lists every form.
- `overlay resize` cannot make an overlay smaller than the files in it.
- An overlay takes its full size on disk from the start, unless you pass `--sparse`. The Btrfs and ZFS filesystems cannot guarantee that space, so keep some disk space free there. When the disk is full, writing in the overlay can fail.
- An overlay also has a limit on the number of files. Each file or directory uses one **inode**, and a larger overlay has more of them. `-p` sets how many it gets for its size when you create it:

| Profile | Use |
|---|---|
| `small` | Many small files, such as Conda and Python packages. |
| `balanced` (default) | General use. |
| `large` | A few large files, such as genomes and databases. |

### Check and repair

An overlay is marked clean when its last container closes it properly. A job that is killed can leave it unmarked. Close every container that uses the overlay, then check it:

```bash
condatainer overlay check env.img            # Check, and make safe repairs
condatainer overlay check env.img -f         # Check everything, even if it is marked clean
condatainer overlay check env.img --repair   # Repair every error, which can lose files
```

Use `--repair` only when the check asks for it, and copy the overlay first. See [Environment Overlay Issues](../troubleshooting/environment_overlay.md#not-shut-down-cleanly) for more.

## Advanced

### Use a helper in a shared folder

A [helper](helper.mdx) that needs a writable environment opens an `.img` for itself, and only one container can do that at a time. So when several people run one in the same shared folder, each needs their own `.img`. Name it `env-$USER.img`:

```bash
cd /shared/lab/rnaseq
condatainer overlay create --sparse env-$USER.img
```

A helper started in this folder uses your own file first, with the shared `env.sqf` under it. `condatainer e` does the same.

- Use it to work and to try packages. When the group needs one, ask the maintainer to add it to `env.sqf`.
- Leave freezing to the maintainer. Freezing `env-$USER.img` replaces the shared `env.sqf`.
- After `env.sqf` is updated, remove your file and create it again, because its packages were installed on top of the earlier snapshot.

### Other ways to freeze

To keep `env.img` instead of removing it, give `--backup` a path:

```bash
condatainer overlay freeze env.img --backup backup/v1  # Keeps it as backup/v1.img
```

If `env.img` was on top of an older `env.sqf`, that snapshot is kept too, as `backup/v1.sqf`.

To write the snapshot somewhere else and leave `env.img` where it is, give a second path in an existing folder:

```bash
condatainer overlay freeze env.img snapshots/v1.sqf
```

A write-protected `env.img` can only be frozen this way.

### Remove a variable the snapshot sets

An `env.img` on top of a snapshot loads the variables of the snapshot too. To drop one, add an `unset` line to the `.env` file of the `.img`:

```bash title="env.img.env"
unset GOPATH
```

The variable is then unset when you use the pair, and the next freeze leaves it out of the new `env.sqf`.

### Fix ownership

The files in an `.img` belong to the user who created it, and only that user can open it as writable. To use an `.img` that you got from someone else, make its files yours:

```bash
condatainer overlay chown env.img                       # Everything owned by you
condatainer overlay chown env.img --root                # Owned by root, for --fakeroot
condatainer overlay chown env.img -u 1001 -g 1001       # A specific owner
condatainer overlay chown env.img -p /cnt_env -p /data  # Only these paths inside the overlay
```

With `--fakeroot`, you appear as `root` inside the container, and the files must belong to `root`. An overlay whose files belong to `root` is opened with fakeroot automatically.

### Make a standalone copy

`overlay unfreeze` copies a whole snapshot into one writable `.img` that works without it:

```bash
condatainer overlay unfreeze env.sqf dev.img
```

- Give the copy a name other than `env.img`, because `env.img` would load `env.sqf` under it again.
- The variables in the snapshot are written to `dev.img.env`.
