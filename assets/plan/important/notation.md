# The header notation: philosophy and goals

Status: Built for the recipe, the run script and the helper. So are the compatibility mechanism (the change tables, `#MIN_VERSION:`, and `source lint` with `--fix`) and the generated header reference. Left: what starts "At the announce".

## Goal

The notation exists to fix three problems of the one before it.

1. **Inconsistency.** Each header had its own form, so the same idea was written differently in different headers.
2. **Parsed by individual packages.** Each package read the headers it needed with its own code, so readers of one header could disagree.
3. **Hard to extend and to maintain.** A new header or option meant changes in several places, and nothing said which options a reader accepted.

## What it does about each

1. A recipe, a run script and a helper all write `#KEY: value options ## comment`, a header is a text or a name with options, and the same rules hold in every header.
2. One Go decoder reads it. Each kind declares the headers and options it reads in one struct, so there is one list per kind and no reader keeps its own. An option a kind does not read is refused.
3. A header or an option is added in one place, and the struct says what a reader accepts. How the notation then changes without breaking a file is the compatibility rule below.

## Design

Three models read the notation: `create` builds a recipe, `run` runs a script with overlays, and `helper` runs a service on a compute node.

- Each has its own needs, so each has headers only it reads.
  - `create`: where a file comes from, the axes of a name, the variables it sets, the test of the result.
  - `run`: how the job runs, and the job's own control.
  - `helper`: parameters, the packages its environment must hold, and whether one may run at a time.
- The models share some parts, and a shared part is written in the same language in every model that has it.

  | Part | `create` | `run` | `helper` |
  |---|---|---|---|
  | Dependencies, `#DEP:` | yes | yes | yes |
  | Resources, `#NCPU:` `#MEM:` `#TIME:` `#GPU:` | yes | yes | yes |
  | Slots, `#SLOT:` | no | yes | yes |
  | Binds, `#BIND:` | no | yes | yes |

- A shared part is defined once and every model that has it takes it whole. A model never re-spells it, so a change to a shared part reaches all of them.
- A common option uses the same word and means the same thing everywhere. `desc=` is always a description, `prompt=` is always a question, `min=` and `max=` are always a range, and `default=`, `values=`, `sort=`, `optional=` and `arch=` read the same in each header that takes them. A word is never reused for another meaning.

## Compatibility

- The form is still being tested. Until the announce, or 1.0 if that comes first, a name, a default or a form may change outright, with no deprecation and no migration.
- From then on a client reads every file written for an earlier client, with the meaning it had.
  - Only additions. A new option defaults to the behavior before it existed.
  - A meaning is never changed in place. A new meaning gets a new name, and a name is never reused.

### Changing a name: deprecate, then retire

The lifecycle is the one config keys follow.

- **Rename or deprecate.** A table beside the struct lists the old spelling, the new one and the release that did it. The old one still works and warns once per line.
- **Retire.** A deprecated name may declare the release that retires it, at a convenient release and in practice a major one. A retired name keeps its own message, and is never reported as an unknown option.
- **Live, old and retired names never collide.** A collision is caught the first time the struct is decoded.
- `source lint` warns of a deprecated spelling and fails on a retired one. `--fix` renames what has a new name.

### An older client and a newer file

- A client refuses what it cannot read, and names the line. It never misreads one.
  - A recipe and a run script refuse a header or option they do not know, since skipping it would build or run something else.
  - A helper skips an unknown header, since its script can tell whether the header was honored and fall back. A client that honors the header exports a variable that says so, and the script tests that, not a version number. A script adds a flag only when the variable is set, as `${CNT_HELPER_X:+--flag "$CNT_HELPER_X"}` does.
  - An unknown option on a header a command reads is refused in every kind.
- A file may carry its own minimum version. A client below it refuses the file. A tool decides the value from the headers the file uses, so no writer works it out by hand.
  - A new header of a helper asks for no minimum, since an older client skips it. A renamed one does.

## At the announce

Compatibility starts at the announce, or at 1.0 if that comes first. No release is recorded before it.

- The names released by then are the starting list. Each one stays: it is read, or it is declared renamed or retired.
- From then on, each addition records the release that added it.
- Until it is retired, an old spelling is read wherever its new one is.

## The three models in detail

What each model needs from the notation, and what it does with it.

### `create`: build an overlay from a recipe

`create` turns a name into an overlay: one read-only file that holds a tool or a dataset. A user types the name, such as `star/2.7.11b`. `create` finds the recipe for it, builds the overlay and installs it, or pulls the one already built from the registry. The recipe says how to build it.

A recipe is one file that builds overlays. Each thing it needs has its own header.

**The name.** The name of a recipe comes from its file path, or from its `#TARGET:` when the file is a template.

- A plain recipe is named by its file path. `recipes/orad/2.7.0` builds `orad/2.7.0`.
- A recipe whose `#TARGET:` holds a token is a template, and is named by it. Its path is not the name.

```
#TARGET: ubuntu24/rstudio-server/{{version}}
```

**A template.** A template is one file that builds many overlays. Each `{{token}}` in the `#TARGET:` stands for a value, and `#PH:` lists the values that token takes. `#PH:` names nothing. It only says what a token may be.

```
#PH: version values=2026.11.1-204,2026.11.0-203,2026.10.1-239 sort=down
```

- A user types the name with the values filled in: `ubuntu24/rstudio-server/2026.11.1-204`.
- The same values are filled into the recipe's headers and script, and that one overlay is built.
- A name that leaves a token open is asked for, or takes its default.

**What it is built from.** A file to download, per machine.

```
#INPUT: pkg arch=amd64 url=https://example.org/tool-linux-x64.tgz
```

Or a file the user is asked for when the build starts.

```
#INPUT: crx arch=amd64 prompt='Paste the cellranger link or the path of the file'
```

The machines the recipe builds for come from these lines. An app may build what it installs, with `pip`, `npm` or a compiler, as long as the result is **self-contained**. A recipe that builds from a downloaded source names its machines, such as `arch=amd64`, and not `noarch`.

**A dependency.** An overlay that must be present when the build runs, with a range. Only a data recipe declares one: an app or an OS recipe is self-contained.

```
#DEP: samtools min=1.10
#DEP: star/{{star_version}}
```

- It resolves to the newest installed release in range, else the newest a recipe source offers.
- In a template, a dependency may use a token, as `#DEP: star/{{star_version}}` does, so each variant depends on its own version.

**What the overlay sets when it is loaded.** A variable, with its value and a description.

```
#ENV: GENOME_FASTA value={prefix}/GRCh38.primary_assembly.genome.fa desc='GRCh38 genome FASTA'
```

**A check of the result.** A command that runs after the build. A failure leaves no overlay.

```
#TEST: cellranger --version
```

**What the build needs from the machine.** The same resource headers as the other models.

```
#NCPU: 8
#MEM: 32G
#TIME: 4h
```

**What it says about itself.** A description, a link, a license, whether it may be redistributed, and its type.

```
#DESC: Claude Code, Anthropic's coding agent for the terminal
#URL: https://github.com/anthropics/claude-code
#LICENSE: LicenseRef-Proprietary
#REDISTRIBUTE: no
#TYPE: app
```

**What keeps the menu current.** A recipe lists the versions it can build, so something has to learn which versions exist. `source update` asks a source of versions, such as conda, GitHub or Docker, and extends the `#PH:` list. Only `source update` reads this header. `create` ignores it.

```
#AUTOUPDATE: ph.version source=conda query=bioconda::star min=2.7.0b
```

**What a key records.** The script without its comment lines, the variables it sets, the selected values, the input files and the dependencies. For a definition, also the upstream image it started from. The wording and layout of a header move no key.

### `run`: run a script with overlays

**The goal.** `run` runs a script inside a container with the overlays the script names, and submits it as a job when it asks for resources. The script says what it needs in its header, so the same script runs the same way on another machine. `run` does not build: a missing overlay is refused with the list of what is missing, before any job is submitted.

**Which overlays it uses.** A dependency, with a range, or the path of an overlay file.

```
#DEP: samtools min=1.10
#DEP: /project/env.img
```

A path takes no range. A name resolves to the newest installed release in range.

**Which type of overlay a name means.** A name is tried as written before the distro is added to it, so an app can answer a name that was meant for the OS. `type=` says which one.

```
#DEP: r/4.4.3 type=os
#SLOT: r type=os choices=r/4.5.3,r/4.4.3
```

- The values are `os`, `app` and `data`. It is the same option on the `#DEP:` and `#SLOT:` of a run script and a helper. A recipe does not take it.
- A candidate of another type is passed over, and the next place is tried. When nothing of the right type is found, the line is refused, or built where the model builds. Another type never stands in.
- A script keeps its bare names, so it works on another distro.
- Without `type=`, a name resolves as before.
- It is not part of a project's pin. It controls how a line resolves and checks what resolved.

**An overlay the user chooses.** A slot. The script declares what it takes, and the user binds one when running. What it declares depends on what the overlay is.

A tool has versions, so a slot for a tool declares a range. Any installed release in the range will do.

```
#SLOT: star min=2.5 bin=STAR desc='STAR version'
```

`--slot star=star/2.7.11b` binds one, and `--slot star=star` takes the newest installed release in range. `bin=` and `env=` check what the overlay provides, here that it has `STAR` in its `{prefix}/bin`. `bin=` also takes an absolute path, such as `/usr/bin/R`.

Data has no version to range over, so a slot for data lists the choices.

```
#SLOT: genome choices=grch38/genome/gencode,grcm39/genome/gencode env=GENOME_FASTA desc='Reference genome'
```

`--slot genome=grch38/genome/gencode` binds one. A list ending in `*` also takes any other overlay. A slot with no `default=` must be bound.

**Slots that change together.** A group. A STAR index and the annotation it was built from must match, so a group binds them with one value. Each choice carries a short name, and a group is bound by that short name.

```
#SLOT: star_index group=species default=human env=STAR_INDEX_DIR choices=human=grch38/star/2.7.11b/gencode47-151,mouse=grcm39/star/2.7.11b/gencodeM36-151
#SLOT: gtf group=species default=human env=ANNOTATION_GTF choices=human=grch38/gtf/gencode/47,mouse=grcm39/gtf/gencode/M36
```

- `--slot species=mouse` binds every slot of the group to its `mouse` choice, so a human index cannot be paired with a mouse annotation by a typing error.
- Every slot of a group lists the same short names, and the defaults are given for all of them or for none.
- Only a run script reads a group. A helper refuses `group=`, since the dashboard fills one slot at a time.

**The order.** Dependencies and slots mount in the order the header writes them, and the later one is on top. An overlay named with `-o` comes after those.

**What the job needs.** Resources.

```
#NCPU: 8
#MEM: 32G
#TIME: 2h
#GPU: a100:2
```

A script with any resource or job header is submitted as a job. A flag on the command line overrides the header.

**What the job needs depends on a slot.** The overlay a slot is bound to can change the resources. A resource line takes a condition, `slot.NAME=VALUE`, and only a run script writes one.

```
#MEM: 32G
#MEM: 56G slot.genome=grch38
#MEM: 48G slot.species=human
```

- The slots are bound first, and then the line whose condition holds is chosen.
- A line with a condition wins when its slots match. The line with no condition is the fallback.
- A header that matches nothing and has no fallback is refused, so a bound overlay never falls silently to a scheduler default.
- A group is a subject too, matched against its short name, as `slot.species=human` does.

**How the job is named and where it goes.**

```
#NAME: align
#OUTPUT: log/align.out
#ERROR: log/align.err
#PARTITION: gpu
#ACCOUNT: mylab
```

A flag on the command line overrides the header, and a native scheduler line such as `#SBATCH` is read by the scheduler, not by this notation.

**How the container runs.** Extra mounts, whether `.img` overlays mount writable, and whether it runs with fakeroot.

```
#BIND: /scratch/data:/data
#WRITABLE:
#FAKEROOT:
```

A flag such as `#WRITABLE:` is on when its line is written, bare or as `true`, and off as `false`.

**In a project.** Names resolve through the project's lock, so the script runs the way the lock pinned it.

**What it refuses.** A header it does not know, since skipping it would run the job without something the script asked for. Every problem of the file is reported at once, before anything is submitted.

### `helper`: run a service on a compute node

**The goal.** `helper run` starts a service, such as RStudio Server or code-server, as a job on a compute node, and gives the user an address to open in a browser. The script says what the service needs and what the user may choose. The command-line help, the dashboard form, the saved defaults and the history are all made from that header, so none of them is written by hand. A helper builds the overlays it is missing before the job starts, because the user is waiting for it.

**What it is.** A description, and whether only one may run at a time.

```
#DESC: RStudio Server (with R from base image)
#SINGLETON:
```

**Which overlays it uses.** A dependency, which may be optional.

```
#DEP: base
#DEP: virtualgl optional=true
```

An optional overlay is mounted when installed and skipped when not. It is never built.

**An overlay the user chooses.** A slot, usually a version. A helper offers a menu, so a slot lists its choices. In a helper, `#DEP:` and `#SLOT:` name overlays, never the path of a file. Its name is its label, and `desc=` adds to it where the name alone does not say enough.

```
#SLOT: igv choices=igv/2.19.9,igv/2.19.8,igv/2.19.7 default=igv/2.19.9 desc='IGV version'
#SLOT: r choices=r/4.6.1,r/4.6.0,r/4.5.3 desc='R version'
```

- A slot with a `default=` starts with it. A slot with none must be chosen, and `helper run` refuses until it is.
- `--slot r=r/4.5` binds one, and a value that is not a choice completes to the newest choice it admits.
- A slot may be `optional=true`, and is then skipped when nothing is chosen. It cannot also have a `default=`.
- `min=` and `max=` limit the releases a slot takes, as in a run script.
- Each overlay is built before the job starts when it is missing.
- `source update` adds each new release to `choices=`, from an `#AUTOUPDATE: slot.NAME ...` line, so the menu stays current.
- A helper has no slot group and no resource conditions.

**A setting the user chooses.** A parameter, which the script reads as a variable.

```
#PARAM: auth default=github values=github,microsoft desc='Authentication provider'
#PARAM: password export=PASSWORD optional=true desc='Password for authentication (empty for no auth)'
```

- `values=` is a closed menu. Without it the parameter is free text.
- A parameter with no `default=` and not `optional=true` is required, and `helper run` refuses until it is given. A required parameter never takes an empty value.
- `export=` names the variable the script reads. Without it the variable is the name as written.
- A variable the job's environment already holds is refused: CondaTainer's own, the scheduler's and Apptainer's.
- `--param name=value` sets one, repeatable, or the dashboard form does.

**An environment overlay.** A writable `env.img` that holds conda packages the service needs.

```
#ENV_PACKAGE: python prompt='Python version'
#ENV_PACKAGE: jupyterlab min=3
#ENV_PACKAGE: r-base prompt='R version' pin=true
#ENV_REQUIRED:
```

- `prompt=` is the question asked for the version when the overlay is created. `min=` and `max=` are the versions the script runs with, and `helper run` checks the installed one.
- `pin=true` recommends pinning the version after creation.
- A listed package is a minimum: the user may install more.
- When there is no overlay, `helper run` offers to create one with the packages. When one is missing a package or has it outside its range, it lists each with its status and offers to install them. It asks each `prompt=` version first.
- `#ENV_REQUIRED:` alone asks only for a writable environment overlay.

**How the link reaches the service.** A mode, one word.

```
#URL_MODE: strip
```

- `subdomain` is the default. The service is served at the root of `{id}.localhost`.
- `strip` and `base` serve it at `/h/{id}/` on the dashboard's origin. `strip` removes the prefix before forwarding, and `base` keeps it.
- A path mode gives the script `CNT_HELPER_BASE_PATH`, `/h/{id}`. A script passes it to an app that takes a base path, and works with it unset.
- The mode is fixed when the run is submitted, since it decides how the app is launched. The `server.helper_url` key decides whether the declared mode is used.
- Another word is an error naming the line and listing the three. A client that does not know the header warns and skips it, and the helper runs at the root as before.

**What the job needs.** The same resource headers as every model, with no condition.

```
#NCPU: 4
#MEM: 16G
#TIME: 12:00:00
```

**How the container runs.** Extra mounts.

```
#BIND: $CNT_HELPER_STATE_DIR/vnc:$HOME/.vnc
```

**What the user does not retype.** A choice is saved as a default for the helper, and a past run's choices come back from its history. A saved or default value fills the form as a placeholder, not as a value.

**What it tolerates.** A header it does not know is warned about and skipped, since the script can tell whether the header was honored and fall back. An unknown option on a header it reads is refused, as in every model.
