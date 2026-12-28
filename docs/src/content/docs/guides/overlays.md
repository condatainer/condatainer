---
title: Module Overlay
description: Find, create, run and manage module overlays of software and data.
---

Overlays are the building blocks of CondaTainer. The `create` command builds **module overlays**: read-only `.sqf` images of an operating system, a tool, or a dataset. `exec` and `run` mount them, and by combining them you can assemble a complete, reproducible environment for your need.

## Find

### Recipes

Use the `search` command to explore available build recipes:

```bash
condatainer search                     # every recipe
condatainer search salmon              # name contains "salmon"
condatainer search grch38 salmon       # contains both words
condatainer search 'grch38/*'          # wildcards and regex also work
condatainer search --desc single-cell  # search the descriptions too
condatainer search --type app,os       # only software and operating systems
```

Each result displays its type, its description and the recipe source. The type is `os` for an operating system, `app` for a tool or `data` for a dataset. You can use `--type` and `--source <name>` to restrict your search to some types or to a specific source.

**Template Recipes:** Some recipes are **templates**: a single recipe designed to build many variants. The `search` command shows a template with the values it can be built with:

```text
grch38/salmon-gencode-template  [data, 924 variants, cnt]
  Salmon {{salmon_version}} transcriptome index for GENCODE {{gencode_version}}
  GRCh38 (k-mer {{kmer_length}})
  → grch38/salmon/{{salmon_version}}/gencode{{gencode_version}}-k{{kmer_length}}
  - salmon_version:   2.14.0, ..., 1.9.0  (33 values)
  - gencode_version:  50, ..., 23  (28 values)
  - kmer_length:      31, *
```

A `*` among the values means the template accepts any custom value. For example, passing `kmer_length` as 25 gives `...-k25`.

A search also matches the names a template can build, and then shows only the values that match:

```text
$ condatainer search cellranger 9
cellranger-template  [app, 20 variants, cnt]
  10x Genomics Cell Ranger {{version}}, single-cell gene expression analysis
  → cellranger/{{version}}
  - version:  9.0.1  (1 of 20)
```

### Conda packages

`search` also finds the Conda package with exactly the name you type. When a recipe has the same name, only the recipe is listed, since `create` uses the recipe:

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

`show` prints the details of one recipe or Conda package, with every version you can create:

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

### From a name

```bash
# Create one from Bioconda
condatainer create samtools/1.22

# Create one from recipe
condatainer create cellranger/9.0.1

# Create several, one overlay each
condatainer create samtools/1.22 bwa

# Create one from a template, by its full name
condatainer create grch38/salmon/2.7.0/gencode47-k31
```

Given the name of a template, `create` asks for each value. Press Enter to take the default:

```text
$ condatainer create grch38/salmon-gencode-template
Target: grch38/salmon/{{salmon_version}}/gencode{{gencode_version}}-k{{kmer_length}}
  salmon_version [2.14.0, ..., 1.9.0] (default: 2.7.0):
  gencode_version [50, ..., 23] (default: 50): 47
  kmer_length [suggested: 31, or any value] (default: 31):
```

When you run `create`, CondaTainer first searches for a recipe; if none is found, it falls back to looking for a Conda package.

- **Version Matching:** A version stands for every release that starts with it. `samtools/1` means all 1.x releases, and `samtools/1.22` means 1.22 and its patches such as 1.22.1. With no version, any release matches. `create` and `run` follow the same rule. For `min=` and `max=` on a `#DEP:` line, see [Limit the version](#limit-the-version).
  - Among the matches, an installed one is preferred. When none is installed, the newest available one is taken.
  - If the version you write exists, you get exactly that one. With samtools 1.22 and 1.22.1 both available, `samtools/1.22` gives 1.22.
  - If it does not exist, you get the newest release that starts with it. With only 1.22.1 available, `samtools/1.22` gives 1.22.1.
  - A Conda pre-release, such as `numpy/2.6.0rc1`, is taken only when you write it in full or no release matches.
  - A data overlay, such as `grch38/genome/gencode`, is always written in full.
- **Templates Fill:** Template targets can be directly created by providing its full rendered name.
- **Dependencies:** Any dependencies declared by a recipe are built automatically. For example, building a Salmon index overlay will create the transcript overlay.

**Build Options:**

| Flag | Effect |
|---|---|
| `--latest` | Take the newest matching version of a bare or partial name, even if one is installed. |
| `--no-prebuilt` | Force fresh build instead of downloading a prebuilt. |
| `--input NAME=VALUE` | Build from a file or link you give for one of the recipe's inputs. See [Use your own file for an input](#use-your-own-file-for-an-input). |
| `-c <channel>` | Look for Conda packages in this channel instead of the configured ones. Repeat it for several. |
| `--zstd-high` | Compress more: a smaller file, but a slower build. The [CLI reference](../reference/cli.md#create) lists the other levels. |
| `--dry-run` | Show what would be built, downloaded or submitted as a job, and do none of it. |

:::note
A build can be submitted to the scheduler as a job. `create` then exits with code 3.
:::

#### Use your own file for an input

Some recipes download a file before they build, such as a genome or a release archive. The recipe calls it an *input* and gives it a name on an `#INPUT:` line. `--input NAME=VALUE` takes the input from VALUE, an `http` or `https` link or the path of a file, in place of the recipe's own source:

```bash
condatainer create --input crx=cellranger-9.0.1.tar.gz cellranger/9.0.1
```

- Use it for a mirror of the recipe's file, or for a file you downloaded yourself because the host refused the download.
- A link that carries your login or a signed token does not belong on the command line. Download the file in your browser and give its path.
- A build submitted as a job reads the path on a compute node, so give a path the compute nodes can see.

### From a group of Conda packages

To bundle several Conda packages into a single overlay, use the `-n` (name) or `-p` (prefix) flags:

```bash
# one overlay named nvim
condatainer create -n nvim nvim nodejs

# one overlay, rnaseq.sqf in this directory
condatainer create -p ./rnaseq salmon star samtools
```

`-f` builds an overlay from a Conda file. If you don't give a location, the overlay is created next to the file.

```bash
condatainer create -f environment.yml  # Conda environment file
condatainer create -f spec.txt         # Conda explicit spec
```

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
# from a link
condatainer create --from https://github.com/coder/code-server/releases/download/v4.151.0/code-server-4.151.0-linux-amd64.tar.gz -n code-server/4.151.0

# from a file, into uv.sqf in this directory
condatainer create --from ./uv-x86_64-unknown-linux-gnu.tar.gz -p ./uv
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
condatainer create --from ./uv-x86_64-unknown-linux-gnu.tar.gz -n uv/0.14.0 --bin uv
```

- For several programs, separate the names with commas or repeat `--bin`.
- `*` stands for any text. Put quotes around it, as in `--bin 'uv*'`.
- `--bin` cannot be used when the archive has its own `bin/` folder. All programs in that folder are commands.

If the message says that the archive layout is not recognized, write a [build recipe](../advanced/custom_recipe.mdx) for the app. A recipe is also the way to offer several versions of an app, or to share it with others.

### From a build recipe

`-f` also builds from a custom build recipe. If you don't give a location, the overlay is created next to the file. `-p` or `-n` overrides that:

```bash
condatainer create -f build.sh
```

### From a Singularity definition or image

You can also build an overlay from a Singularity definition file or an image. `-f` takes a file or a sandbox directory, and `--from` takes an image URI:

```bash
condatainer create -f image.def     # Singularity definition
condatainer create -f image.sif     # Singularity image
condatainer create -f my-sandbox/   # Sandbox directory
condatainer create --from docker://ubuntu:24.04 -p ./ubuntu
```

An image URI starts with a scheme such as `docker://`. It needs a destination name (`-n`) or prefix (`-p`).

### Where it goes

By default, an overlay is saved to the writable shared installation directory. Otherwise, it is saved to your personal directory. You can run `condatainer list` to see where each overlay resides.

You can customize the destination using these flags:

- **`-l <layer>`**: Explicitly choose the destination [layer](layers.md). Use `u` (or `user`) for your personal directory, and `e` (`extra-root`) or `r` (`cnt-root`) for a shared directory.
- **`-n <name>`**: Set the name of the overlay, such as `nvim` or `uv/0.14.0`. Use it as `exec -o nvim`.
- **`-p <prefix>`**: Write the overlay as a specific file (e.g., `rnaseq.sqf`). To use it, refer to the overlay by its path (e.g., `exec -o ./rnaseq.sqf`).

## Run

`exec` starts a container with the overlays given by `-o`. With a command, it runs it; without one, it opens a Bash shell:

```bash
condatainer exec \
  -o salmon/2.7.0 \
  -o grch38/salmon/2.7.0/gencode47-k31
```

Each `-o` takes one overlay:

- **A name**, such as `salmon/2.7.0`. A tool or OS name can be shorter: `salmon` or `salmon/2` uses the newest installed version it matches.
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

The `e` command is a shorter way to write `exec`. Overlays go before `--` without `-o`, and the command goes after it:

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

**Useful flags for `exec`, `e` and `run`:**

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

When the node has an NVIDIA or AMD GPU, `exec`, `e`, `run` and [helpers](helper.mdx) make it available inside the container automatically. To request GPUs from the scheduler, see [Important Resource Flags](scheduler.mdx#important-resource-flags).

- To turn this off, run `condatainer config set autoload_gpu false` (see [Configuration](config.md)).
- With it off, `run` and helpers still use the GPU when they request one with `-g` or a `#GPU:` line.
- With it off, `--load-gpu` on `exec` or `e` makes the GPU available for that one command.

### In a script

To run your own scripts inside a container, define the required overlays using `#DEP:` lines. You can then execute the script using `run`:

```bash title="quant.sh"
#!/bin/bash
#DEP: salmon/2.7.0
#DEP: grch38/salmon/2.7.0/gencode47-k31

salmon quant -i "$SALMON_INDEX_DIR" -l A \
  -1 "$1".fq.gz -2 "$1".fq.gz -o quant/"$1"
```

```bash
condatainer run quant.sh sample1
```

- A `#DEP:` line takes an overlay name as `-o` does, or the path of an overlay file such as `/project/env.img`.
- A tool or OS name can be shorter than its version, such as `samtools/1` or `r/4.6`. CondaTainer picks the newest installed version it matches, as [Version Matching](#from-a-name) says. A data overlay such as `grch38/genome/gencode` is written in full.
- `run` submits a script that has scheduler directives or job headers, such as `#NCPU:`, as a job. Any other script runs on the current machine. See [Scheduler](scheduler.mdx).
- The [Header Reference](../reference/headers.md#run-script) lists every header of a run script, its options and examples.

#### Limit the version

`min=` and `max=` choose among the installed overlays of a tool by the version in their name, and both bounds are included. They never look inside an overlay, so they cannot check the version of the program it holds.

```bash
#DEP: samtools/1 min=1.10 max=1.25
```

- The line above takes samtools 1.10 through 1.25.x. `max=1.25` includes every release that starts with it, such as 1.25.3, and not 1.26. So `samtools max=1.22` can give 1.22.1. To get exactly 1.22, write `samtools/1.22`.
- `samtools/1` stands for every 1.x release, so keep `min=` and `max=` within 1.x. Without a version in the name, the range can cross major versions: `samtools min=1.10 max=2` takes 1.10 through 2.x.
- Only a name whose version starts with a digit counts, such as `samtools/1.22`. `run` takes the newest of those in range.

#### Pick the kind of overlay

A name is tried as written first, then with the `default_distro` added. With an app `r/4.4.3` installed, `#DEP: r/4.4.3` mounts that app, and the OS overlay `ubuntu24/r/4.4.3` is never reached. `type=` names the kind that may answer:

```bash
#DEP: r/4.4.3 type=os
```

- `type=` is `os`, `app` or `data`. An overlay of another kind is passed over, and the next place is tried.
- Another kind never stands in for the one named.
- Without `type=`, a name resolves as above.

### Swap an overlay with a slot

A `#DEP:` names one fixed overlay. A **slot** names a place that different overlays can fill, such as a reference index. The script reads the same variable whichever overlay fills the slot:

```bash title="quant.sh"
#!/bin/bash
#DEP: salmon/2.7.0
#SLOT: index default=grch38/salmon/2.7.0/gencode47-k31 env=SALMON_INDEX_DIR

salmon quant -i "$SALMON_INDEX_DIR" -l A \
  -1 "$1".fq.gz -2 "$1".fq.gz -o quant/"$1"
```

```bash
condatainer run quant.sh sample1
condatainer run --slot index=grch38/salmon/2.7.0/gencode47-decoy-k31 quant.sh sample1
```

- The word after `#SLOT:` is the slot name.
- `default=` is the overlay used when `--slot` does not name the slot. A slot with no `default=` must be filled.
- `--slot NAME=OVERLAY` fills one slot. The overlay is written as in a `#DEP:` line. Write one `--slot` for each slot.
- A slot overlay is mounted where its `#SLOT:` line sits among the `#DEP:` lines, and a later line is on top of an earlier one. Write the `#SLOT:` after the `#DEP:` it must cover.

#### Check what the overlay provides

`env=` lists the variables the overlay must export, and `bin=` lists the commands it must have. A command is a name, found in the overlay's `bin/`, or an absolute path:

```bash
#SLOT: index env=SALMON_INDEX_DIR
#SLOT: trimmer bin=trim_galore
#SLOT: base bin=/usr/bin/R type=os
```

A slot takes only an overlay that has them.

#### Limit what a slot takes

`choices=` lists the overlays the script supports. The list is closed: only those can fill the slot, and any other value is refused with the list of choices. End the list with `*` to also accept overlays that are not listed.

```bash title="align.sh"
#SLOT: gtf default=human \
#   choices=human=grch38/gtf/gencode/47,\
#           mouse=grcm39/gtf/gencode/M36
```

A `\` at the end of a header continues it on the next line, which starts with `#`. See [Wrapping a long line](../reference/headers.md#wrapping-a-long-line).

For an open list, write `*` last: `choices=human=grch38/gtf/gencode/47,mouse=grcm39/gtf/gencode/M36,*`.

A choice can have a **short name** before an `=`, such as `human`. A short name uses letters, digits and underscores, and starts with a letter. `default=` takes a short name too, and slots in a [group](#bind-several-slots-with-one-value) change together by their short names.

Fill the slot on the command line in any of these ways:

| You write | The slot takes |
|---|---|
| `--slot gtf=mouse` | The choice with that short name, `grcm39/gtf/gencode/M36`. |
| `--slot gtf=grcm39/gtf/gencode/M36` | The choice by its full name. |
| `--slot r=r/4.5` | The newest choice that starts with it. With `choices=r/4.6.1,r/4.5.3`, that is `r/4.5.3`. |
| `--slot gtf=my/custom` | Refused, unless the list is open. |

A tool or OS overlay can be written with a shorter version, such as `r/4.5`. A data overlay is always written in full.

`min=` and `max=` limit the release a slot takes, and `type=os`, `type=app` or `type=data` limits the kind of overlay, as on a `#DEP:`.

#### Bind several slots with one value

When slots must change together, such as an annotation and its index, give them the same `group=`. One `--slot` value then fills all of them by short name:

```bash title="align.sh"
#SLOT: gtf group=species default=human \
#   choices=human=grch38/gtf/gencode/47,\
#           mouse=grcm39/gtf/gencode/M36
#SLOT: star_index group=species default=human \
#   choices=human=grch38/star/2.7.11b/gencode47-151,\
#           mouse=grcm39/star/2.7.11b/gencodeM36-151
```

```bash
condatainer run --slot species=mouse align.sh
```

- A slot in a group needs `choices=` with a short name on every choice. Every slot of the group lists the same short names.
- The defaults are given for all slots of the group or for none, each with the same short name.
- Give the group a name that no slot uses.
- Fill the group by its own name, as `--slot species=mouse`, and do not also write one of its slots.
- To use an overlay outside the choices, end that slot's `choices=` with `*` and write every slot of the group: `--slot gtf=my/custom --slot star_index=human`. Write all of them, not only some.

To give the script different CPUs, memory or time for each overlay, see [Resources by overlay](scheduler.mdx#resources-by-overlay).

### Install what a script needs

A script needs the overlays of its `#DEP:` lines, and the default and every choice of its `#SLOT:` lines.

Install the ones that are missing in one step. The version rule is the one above:

```bash
condatainer create --needed-by quant.sh            # One script
condatainer create --needed-by src/                # Every script in src/ and its subfolders
condatainer create --needed-by --dry-run quant.sh  # Only show the plan
```

It lists what each script needs and what it will do, then asks first. Add `-y` to skip the question.

In a folder, these are skipped:

- Folders whose names start with a dot, such as `.git`.
- Symbolic links to folders, such as `src/data -> /scratch/data`. To read that folder too, add it to the command: `create --needed-by src/ src/data`.
- Build recipes.

In a locked project, `create --needed-by` is refused. Run `condatainer project restore` to install the pinned overlays instead. See [Install the Overlays](project.mdx#install-the-overlays) and [Try the Example](project.mdx#try-the-example).

### A bad header

`run` reads every header before it starts or submits anything, and reports all the problems of the script together:

```text
[CNT✗] Cannot parse bad.sh:
bad.sh:3: #FOO: is not a run script header in CondaTainer 0.2.0
bad.sh:4: #MEM: no value is given
bad.sh:5: #NCPU: "0" is not a positive whole number
```

- Each line is the file, the line number, the header and what is wrong.

## Manage

```bash
condatainer list                             # List everything installed, by layer
condatainer list salmon                      # List installed containing "salmon"
condatainer inspect salmon/2.7.0             # Show details and environment variables
condatainer inspect --validate salmon/2.7.0  # Also check the file for damage
condatainer create -u salmon/2.7.0           # Rebuild an installed overlay
```

- A [layer](layers.md) is a directory that holds overlays, such as your own or your group's.
- `create -u` works on an overlay in use. See [Updating an Overlay](layers.md#updating-an-overlay).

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
- Use `condatainer remove` for overlay files too. `rm` deletes a file that a container is using, which can break that container.
