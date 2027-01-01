---
title: Module Overlay
description: Find, create, run and manage module overlays of apps and data.
---

A **module overlay** is a read-only `.sqf` file that holds an app, a data set or an operating system. This page follows one from start to end: find what you can create, create it, run with it, and keep what you have installed in order.

## Find

`create` works from a recipe or from a Conda package, and `search` finds both.

### Recipes

With no name, `search` lists every recipe. Add words to narrow it down:

```bash
condatainer search                     # Every recipe
condatainer search salmon              # Name contains "salmon"
condatainer search grch38 salmon       # Contains both words
condatainer search 'grch38/*'          # Wildcards and regex also work
condatainer search --desc single-cell  # Search the descriptions too
condatainer search --type app,os       # Only apps and operating systems
```

Each result displays its type, its description and the recipe source. The type is `os` for an operating system, `app` for an app or `data` for a data set. You can use `--type` and `--source <name>` to restrict your search to some types or to a specific source.

**Template Recipes:** Some recipes are **templates**: a single recipe designed to build many variants. The `search` command shows a template with the values it can be built with:

```text
grch38/salmon-gencode-template  [data, 924 variants, cnt]
  Salmon {{salmon_version}} transcriptome index for GENCODE {{gencode_version}}
  GRCh38 (k-mer {{kmer_length}})
  → grch38/salmon/{{salmon_version}}/gencode{{gencode_version}}-k{{kmer_length}}
  - salmon_version:   2.14.0, ..., 1.9.0  (33 values)
  - gencode_version:  50..23
  - kmer_length:      31, *
```

The values are written in three ways:

- `2.14.0, ..., 1.9.0  (33 values)` is a long list, cut to its two ends. `condatainer show` prints all of it.
- `50..23` is a range: every whole number from 50 to 23.
- `*` means that any other value works too. For example, a `kmer_length` of 25 gives `...-k25`.

A search also matches the names a template can build, and then shows only the values that match:

```text
$ condatainer search cellranger 9
cellranger-template  [app, 20 variants, cnt]
  10x Genomics Cell Ranger {{version}}, single-cell gene expression analysis
  → cellranger/{{version}}
  - version:  9.0.1  (1 of 20)
```

### Conda packages

`search` also finds the Conda package with exactly the name you type. When a recipe has the same name, only the recipe is listed, since `create` uses the recipe. A Conda package counts as an `app` for `--type`:

```text
$ condatainer search samtools
samtools (bioconda)
  Tools for dealing with SAM, BAM and CRAM files
  - version:  1.25, ..., 0.1.12  (42 values)
```

If you do not know the exact name, add `--conda` to list the Conda packages with a similar name:

```bash
condatainer search --conda samtool              # Packages with "samtool" in the name
condatainer search --conda -c bioconda samtool  # In this channel only
```

Alternatively, you can search directly on [anaconda.org](https://anaconda.org). Any package found there can be created as an overlay, provided it belongs to one of your configured channels (which default to `conda-forge` and `bioconda`).

### Show the details

Once you have found a name, `show` prints its details, with every version you can create:

```bash
condatainer show cellranger          # A recipe
condatainer show samtools            # A Conda package
condatainer show samtools/1.22       # One version
condatainer show conda-forge::codex  # The Conda package, when a recipe has the same name
```

```text
$ condatainer show samtools
Conda Package
  Name:          samtools
  Description:   Tools for dealing with SAM, BAM and CRAM files
  Homepage:      https://github.com/samtools/samtools
  License:       MIT
  Channel:       bioconda
  Installed:     no
Versions (42)
  1.25, 1.24, 1.23.1, 1.23, 1.22.1, 1.22, 1.21, 1.20, 1.19.2, 1.19.1, 1.19,
  ...
```

- For a recipe, it also shows what the build needs, such as CPUs and memory, and the environment variables the overlay sets.
- A recipe with several values is shown by the name `search` prints first, such as `grcm39/star-gencode-template`.

## Create

What you give `create` depends on what you have:

| You have | Write |
|---|---|
| [A recipe or package name](#from-a-name) | `create salmon/2.7.0` |
| [Several Conda packages, or a Conda file](#from-a-group-of-conda-packages) | `create -n <name> <packages>`<br>`create -f environment.yml` |
| [A downloaded app](#from-a-downloaded-app) | `create -n <name> --from <file>` |
| [Your own build recipe](#from-a-build-recipe) | `create -f build.sh` |
| [A definition file or an image](#from-a-definition-file-or-a-sif-image) | `create -f image.def`<br>`create --from docker://...` |

### From a name

This is the usual way. CondaTainer looks for a recipe of that name first, and then for a Conda package:

```bash
# From a Conda package
condatainer create samtools/1.22

# From a recipe
condatainer create cellranger/9.0.1

# Several, one overlay each
condatainer create samtools/1.22 bwa

# From a template, by the full name it builds
condatainer create grch38/salmon/2.7.0/gencode47-k31
```

If a recipe needs other overlays, they are created first. The Salmon index above needs `salmon/2.7.0` and the transcript sequences, for example.

You do not have to know the full name of a template. Give the template's own name, and `create` asks for each value:

```text
$ condatainer create grch38/salmon-gencode-template
Target: grch38/salmon/{{salmon_version}}/gencode{{gencode_version}}-k{{kmer_length}}
  salmon_version [2.14.0, ..., 1.9.0] (default: 2.7.0):
  gencode_version [50..23]: 47
  kmer_length [suggested: 31, or any value]: 31
```

Press Tab to see every value, or type the start of one first to narrow the list. Press Enter to take a default. The default for the version of an app is the newest one you have installed, or else the newest in the list.

### Versions

A version stands for every release that starts with it:

| You write | You get |
|---|---|
| `samtools/1.22` | 1.22. If there is no 1.22, its newest patch, such as 1.22.1. |
| `samtools/1` | The newest 1.x release |
| `samtools` | The newest release |

- An installed overlay that matches is used before a newer one is created. `--latest` takes the newest instead.
- `create` and `run` follow the same rule. To set a lowest or highest version in a script, see [Limit the version](scripts.mdx#limit-the-version).
- A Conda pre-release, such as `numpy/2.6.0rc1`, is taken only when you write it in full or no release matches.
- A data overlay, such as `grch38/genome/gencode`, is always written in full.

### Build options

These flags change how an overlay is built:

| Flag | Effect |
|---|---|
| `--latest` | Take the newest matching version of a bare or partial name, even if one is installed. |
| `--no-prebuilt` | Force fresh build instead of downloading a prebuilt. |
| `--input NAME=VALUE` | Build from a file or link you give for one of the recipe's inputs. See [Use your own file for an input](#use-your-own-file-for-an-input). |
| `-c <channel>` | Look for Conda packages in this channel **instead of** the configured ones. Repeat it for several, and usually add `-c conda-forge` last, since most packages need others from there. |
| `--zstd-high` | Compress more: a smaller file, but a slower build. The [CLI reference](../reference/cli.md#create) lists the other levels. |
| `--dry-run` | Show what would be built, downloaded or submitted as a job, and do none of it. |

:::note
A build can be submitted to the scheduler as a job. `create` then exits with code 3.
:::

### Use your own file for an input

Some recipes download a file before they build, such as a genome or a release archive. The recipe calls it an *input* and gives it a name on an `#INPUT:` line. `--input NAME=VALUE` takes the input from VALUE, an `http` or `https` link or the path of a file, in place of the recipe's own source:

```bash
condatainer create --input crx=cellranger-9.0.1.tar.gz cellranger/9.0.1
```

- Use it for a mirror of the recipe's file, or for a file you downloaded yourself because the host refused the download.
- A link that carries your login or a signed token does not belong on the command line. Download the file in your browser and give its path.
- A build submitted as a job reads the path on a compute node, so give a path the compute nodes can see.

### From a group of Conda packages

Packages that you always use together can share one overlay. To bundle them, use the `-n` (name) or `-p` (prefix) flags:

```bash
# One overlay named nvim
condatainer create -n nvim nvim nodejs

# One overlay, rnaseq.sqf in this directory
condatainer create -p ./rnaseq salmon star samtools
```

`-f` builds an overlay from a Conda file. If you don't give a location, the overlay is created next to the file.

```bash
condatainer create -f environment.yml  # Conda environment file
condatainer create -f spec.txt         # Conda explicit spec
```

A Conda environment file can also list Python packages for `pip`, by name or by address:

```yaml title="environment.yml"
dependencies:
  - python=3.12
  - pip
  - pip:
      - cowsay==6.1
      - git+https://github.com/benjaminp/six@1.17.0
```

`create -f` reads only this one file, so write each package in it. For a package in a folder of yours, or a list in a `requirements.txt`, make a [writable environment](environments.md), install it there with `pip`, and [freeze it](environments.md#freeze).

`--desc` sets the description that `condatainer list --desc` shows for the overlay:

```bash
condatainer create -n nvim nvim nodejs --desc "Neovim with Node.js"
```

It also works with one Conda package. A Conda package takes its description from the newest release, which can be wrong for an older version.

```bash
condatainer create trim-galore/0.6.10 --desc "Python wrapper around Cutadapt and FastQC"
```

A Conda file can carry its own description in a `#DESC:` line before its first key. `--desc` replaces it.

```yaml
#DESC: RNA-seq quantification tools
name: rnaseq
dependencies:
  - salmon
  - star
```

`--desc` describes the resulting overlay: one Conda package, or `-n`, `-p` or `-f`.

### From a downloaded app

Some apps have no recipe and no Conda package. Their release page offers a file to download instead: an archive such as `.tar.gz`, or the program itself. `--from` builds an overlay from that file. Give its link, or its path if you already downloaded it, and name the overlay with `-n` or `-p`:

```bash
# From a link
condatainer create -n code-server/4.151.0 --from https://github.com/coder/code-server/releases/download/v4.151.0/code-server-4.151.0-linux-amd64.tar.gz

# From a file, into uv.sqf in this directory
condatainer create -p ./uv --from ./uv-x86_64-unknown-linux-gnu.tar.gz
```

A release page often lists many files. Take the one for Linux and your cluster's CPU. Its name usually has `linux` and `amd64` or `x86_64` in it. It must be a `.tar.gz`, a `.tar.xz` or a single program.

The end of the output lists the programs you can run. Their names may differ from the overlay's name:

```text
[CNT✓] ./uv.sqf installed
[CNT] Programs in uv: uv, uvx
```

```bash
condatainer exec -o ./uv.sqf uv --version
```

An archive may hold several programs. To have only some of them as commands, name them with `--bin`:

```bash
condatainer create -n uv/0.14.0 --from ./uv-x86_64-unknown-linux-gnu.tar.gz --bin uv
```

- For several programs, separate the names with commas or repeat `--bin`.
- `*` stands for any text. Put quotes around it, as in `--bin 'uv*'`.
- `--bin` cannot be used when the archive has its own `bin/` folder. All programs in that folder are commands.

If the message says that the archive layout is not recognized, write a [build recipe](../advanced/custom_recipe.mdx) for the app. A recipe is also the way to offer several versions of an app, or to share it with others.

### From a build recipe

When none of the above fits, you can write the build steps yourself in a [build recipe](../advanced/custom_recipe.mdx). `-f` builds from it. The overlay is created next to the file, unless you give `-p` or `-n`:

```bash
condatainer create -f build.sh
```

### From a definition file or a SIF image

You can also build an overlay from the files that Apptainer and Singularity use: a **definition file** (`.def`), which describes how to build an image, or a **SIF** image (`.sif`, Singularity Image Format). `-f` takes a file or a sandbox directory, and `--from` takes an image URI:

```bash
condatainer create -f image.def     # Definition file
condatainer create -f image.sif     # SIF image
condatainer create -f my-sandbox/   # Sandbox directory
condatainer create -p ./ubuntu --from docker://ubuntu:24.04
```

An image URI starts with a scheme such as `docker://`. It needs a destination name (`-n`) or prefix (`-p`).

### Where it goes

By default, an overlay is saved to the writable shared installation directory. Otherwise, it is saved to your personal directory. You can run `condatainer list` to see where each overlay resides.

You can customize the destination using these flags:

- **`-l <layer>`**: Explicitly choose the destination [layer](layers.mdx). Use `u` (or `user`) for your personal directory, and `e` (`extra-root`) or `r` (`cnt-root`) for a shared directory.
- **`-n <name>`**: Set the name of the overlay, such as `nvim` or `uv/0.14.0`. Use it as `exec -o nvim`.
- **`-p <prefix>`**: Write the overlay as a specific file (e.g., `rnaseq.sqf`). To use it, refer to the overlay by its path (e.g., `exec -o ./rnaseq.sqf`).

## Run

`exec` starts a container with the overlays given by `-o`. With a command, it runs it; without one, it opens a Bash shell. Here the shell has an app and its index:

```bash
condatainer exec \
  -o salmon/2.7.0 \
  -o grch38/salmon/2.7.0/gencode47-k31
```

Each `-o` takes one overlay:

- **A name**, such as `salmon/2.7.0`. An app or OS name can be shorter: `salmon` or `salmon/2` uses the newest installed version it matches.
- **A file**, such as `./rnaseq.sqf` or `env.img`.

Inside the container:

- **System:** With no OS overlay, the container uses `<default_distro>/base`, such as `ubuntu24/base`.
- **Programs:** The programs of each overlay are on `PATH`, so you can run them by name.
- **Data:** A data overlay sets environment variables that point to its files, such as `$SALMON_INDEX_DIR`. The Bash shell lists them when it starts, and `condatainer inspect <name>` shows them too.

:::caution
Never write a data overlay's variables directly on an `exec` or `e` command line. The host shell expands them before the container starts, and there they are empty:

```bash
# WRONG: -i gets an empty path
condatainer exec -o salmon/2.7.0 \
  -o grch38/salmon/2.7.0/gencode47-k31 \
    salmon quant -i "$SALMON_INDEX_DIR" ...
```

Instead, write [a script](#in-a-script), or wrap it in `bash -c '...'` with single quotes (no expansion):

```bash
condatainer exec -o salmon/2.7.0 \
  -o grch38/salmon/2.7.0/gencode47-k31 \
  bash -c '
    salmon quant -i "$SALMON_INDEX_DIR" ...
  '
```
:::

### A shorter way: `e`

When you work interactively, `e` saves typing. Overlays go before `--` without `-o`, and the command goes after it:

```bash
condatainer e salmon/2.7.0 \
  grch38/salmon/2.7.0/gencode47-k31 \
  -- salmon --version
```

`e` also loads an [environment overlay](environments.md) from the current directory. It uses the first of these it finds:

1. `env-$USER.img`, your own one in a shared directory
2. `env.img`
3. `env.sqf`, a read-only snapshot

It loads none of them when you name an environment overlay yourself, or with `-n`.

`exec` and `e` open `.img` overlays differently:

| Command | `.img` overlays | To change it |
|---|---|---|
| `exec` | read-only | `-w` makes them writable |
| `e` | writable | `-r` makes them read-only |

### Useful flags

These flags work with `exec`, `e` and `run`. Most of the time you need none of them:

| Flag | Effect |
|---|---|
| `--bind HOST[:CONTAINER[:ro\|rw]]` | Make a host path available inside the container. |
| `--env KEY=VALUE` | Set an environment variable inside the container. |
| `--fakeroot` | Appear as `root` inside the container. |
| `--usage` | Print the time, CPU and memory the command used. `exec` and `run` only. |

**`--bind`:**

- Repeat `--bind` for more paths. With no `CONTAINER`, the path appears inside at the same path as on the host.
- `ro` mounts it read-only and `rw` read-write. `--bind /ref::ro` is short for `--bind /ref:/ref:ro`.
- CondaTainer follows a link in the host path to its real path. With no `CONTAINER`, the path appears inside at the real path, and a `CONTAINER` you write is kept as written.
- To protect files, bind the link's real path read-only. `readlink -f` shows it.

**`--env`:**

- A `$` in an `--env` value is read inside the container, where `$HOME` is the container's `HOME` and `$PATH` is its `PATH`.
- Use `\$` for a literal `$`.

**Apptainer flags:** `exec` and `e` pass any flag they do not know to Apptainer. Write its value with `=`:

```bash
condatainer exec --home=/custom -o salmon/2.7.0 salmon --version
```

### GPUs

When the node has an NVIDIA or AMD GPU, `exec`, `e`, `run` and [helpers](helper.mdx) make it available inside the container automatically. To request GPUs from the scheduler, see [Common job settings](scheduler.mdx#common-job-settings).

- To turn this off, run `condatainer config set autoload_gpu false` (see [Configuration](config.md)).
- With it off, `run` and helpers still use the GPU when they request one with `-g` or a `#GPU:` line.
- With it off, `--load-gpu` on `exec` or `e` makes the GPU available for that one command.

### In a script

For work you repeat, write the overlays into a script with `#DEP:` lines, and start it with `run`:

```bash title="quant.sh"
#!/bin/bash
#DEP: salmon/2.7.0
#DEP: grch38/salmon/2.7.0/gencode47-k31

salmon quant -i "$SALMON_INDEX_DIR" -l A -r reads.fq -o quants
```

```bash
condatainer run quant.sh
```

[Scripts](scripts.mdx) covers this in full.

## Manage

Overlays add up as you work. These commands show what you have, and keep it in good shape:

```bash
condatainer list                             # List everything installed, by layer
condatainer list salmon                      # List installed containing "salmon"
condatainer inspect salmon/2.7.0             # Show details and environment variables
condatainer inspect --validate salmon/2.7.0  # Also check the file for damage
condatainer create -u salmon/2.7.0           # Rebuild an installed overlay
```

- A [layer](layers.mdx) is a directory that holds overlays, such as your own or your group's.
- `create -u` works on an overlay in use. See [Update an overlay](layers.mdx#update-an-overlay).

### Remove an overlay

Name what to remove, or give the path of an overlay file:

```bash
condatainer remove samtools/1.22                # One overlay
condatainer remove samtools/1.22 fastqc/0.12.1  # Several, each by its full name
condatainer remove salmon                       # Every overlay with "salmon" in its name
condatainer remove old/env.img tools.sqf        # Overlay files, by path
```

- It lists what it found, and asks before it removes anything.
- An overlay that is write-protected or in use is kept.
- Use `condatainer remove` for overlay files too. It checks whether a container is using the file, and plain `rm` does not.
