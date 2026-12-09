# Projects and name resolution: goal and design

## Goal

The goal of CondaTainer and of the project lock is **reproducibility**, and they cover one part of it. An analysis is its input, its code and its environment.

| Part | Kept by |
|---|---|
| environment | CondaTainer, with the project lock |
| code | git |
| input data | public or private repositories, such as GEO, Zenodo, and TCGA |

Of the input, CondaTainer handles the reference data alone. It is packed as an overlay and is part of the environment.

So for CondaTainer, an analysis is reproducible when it runs in the same environment.

- An environment is made of overlays. Each is one read-only file, so what a script mounts does not change while it is the same file.
- **An analysis has no update step**. The version a script ran with stays written in it.
- A locked script is not affected by what changes around it: a newer release installed, another script added to the project, or another machine.

## Scripts and their overlays

An analysis has two kinds of script. A **run script** does the upstream analysis, such as alignment and counting, as a job. A **helper** serves the downstream analysis, such as RStudio Server or code-server, where someone works interactively.

Both say in their header which overlays they need. `#DEP:` names one that is always mounted. `#SLOT:` declares one the user chooses when starting it.

```
#!/bin/bash
#DEP: star/2.7.11b
#DEP: samtools/1.24
#SLOT: star_index env=STAR_INDEX_DIR default=grch38/star/2.7.11b/gencode47-151 choices=grch38/star/2.7.11b/gencode47-151,grcm39/star/2.7.11b/gencodeM36-151
#NCPU: 8
#MEM: 40G

STAR --genomeDir "$STAR_INDEX_DIR" ...
```

A helper writes the same two lines, and may mark either one `optional=true`. It then starts without that overlay when there is none. A run script cannot.

```
#DEP: base
#DEP: virtualgl optional=true
#SLOT: r choices=r/4.6.1,r/4.5.3
```

## What a project is

A project is a folder that records which overlays its analysis runs in. The record is `cnt-lock/`, and it goes into git with the scripts.

### Which project

A command works in the project where the user stands, not the one the script is in, and `--no-project` leaves the lock out. That is the nearest project at or above. `run`, `exec`, `e` and the project commands can name another with `--project`. A helper stands where it is started, or in the folder given with `--cwd`. A run warns when the script belongs to a project other than the one it uses.

## Common cases

### Starting a project from scratch

```
install overlays → project init → write scripts with #DEP: → run until they work → project lock → project validate → commit
```

`project init` creates the project, and `project lock` never does. Run early, it makes the trial runs use the project's root. A line is pinned only under its full name, which a run shows beside each one. The scripts and `cnt-lock/` are committed together.

### Picking up a project

Someone else's, or an earlier one of the user's own.

```
clone → project restore → run
```

Restore supplies every pinned overlay, reusing what is installed, so no version is chosen again. A frozen environment comes only from a registry it was pushed to. Changing the analysis from here follows the first case, from writing the scripts.

### Along the way

| Case | What happens |
|---|---|
| working from a subfolder | every command finds the nearest project above, and a project command says which. A file typed to one is read from where the user stands |
| a project inside another | only `project init` creates one, and it says which project it is inside |
| an installed overlay is removed, or rebuilt under the same name | the project still wants the pinned build, and `project restore` brings it back without destroying the newer one |
| a submitted job | it reads the lock when it starts, so a lock changed while it waits in the queue applies to it |

## What the lock records

A **pin** records the exact overlay that answers a name, with what is needed to get it again: its description and the sources it was built from. A checkout is then enough to rebuild the environment on a machine that has never run CondaTainer. A frozen environment is the exception, since it has no recipe.

An overlay has two keys.

- Its **identity** names one exact build.
- Its **equivalence key** is shared by builds that can stand in for each other.

A project accepts an equivalent build by default, and can be set to accept the identical one alone.

The container root (base image) is recorded too. A project never takes the root, or the distro a bare name means, from the machine it happens to be on.

## Resolving

**One set of rules.** `exec`, `run`, slots, the helper and the dashboard turn a name into an overlay the same way, so one name does not mean two things in two commands.

**A name.** It is tried as written, and then under the distro. `type=` says whether it means an OS, an app or a data overlay. It controls how a line resolves and checks what resolved, and is not part of a pin.

**Outside a project** a name resolves against what is installed, and a shorter name takes the newest release it admits.

**In a project** the lock answers first.

1. The line's own pin.
2. Otherwise another line's pin that the name admits, newest first.
3. Otherwise what is installed.

A pin that matched must be satisfied. When no accepted copy is on the machine, a run is refused and names `project restore`, and a helper restores it. Neither moves on to another build. Only the first of the three is reproducible, and the other two are marked.

A slot resolves the same way. A value the lock does not record can still be bound, and is marked.

### What the user sees

Whether a mount is reproducible is shown where it is mounted. A pinned overlay is written with its identity, and anything else carries a note.

```
samtools/1.24 → samtools/1.24@4b53c17660b5
samtools → samtools/1.24@4b53c17660b5  (not pinned)
bcftools → bcftools/1.24  (not pinned)
```

A dry run lists every line of the script the same way, with the lines that nothing answers.

## The environment overlay

A writable `.img` environment has no identity, so an analysis that used it is not reproducible until it is frozen into `env.sqf` and pinned. Frozen, the tree of files in it is its identity. While a helper uses a writable `.img`, `project status` and `project lock` say that the environment is not pinned until it is frozen.

| Stage | The environment | The pin |
|---|---|---|
| developing | packages go into the `.img`, which is frozen now and then | none: `env.sqf` is only suggested |
| settled | `env.sqf` stays as it is | the user pins `env.sqf` |
| more packages | they go into a new `.img` on top | `env.sqf` is unchanged and still pinned |
| frozen again | `env.sqf` is a different file | the user pins it again, or unpins it and goes back to developing |

**A pinned `env.sqf` is held to its pin**, like any other overlay, whether or not a `.img` is on it and however that `.img` is mounted. The `.img` can change, and the `env.sqf` under it stays frozen.

- A changed or missing `env.sqf` is refused before anything starts. A helper restores a missing one instead, and `e` only warns about what it loads by itself.
- A changed one is never overwritten on its own.

The ways out of a changed `env.sqf`:

- `project pin` keeps the new environment, and `project unpin` goes back to developing.
- `project restore` brings back the pinned one, and overwrites the changed file only when told to.

**In a shared project folder**, `env.sqf` and the lock are shared. When one person freezes the environment and pins it again, the others' helpers work with the new one.

A frozen environment has no recipe, so a checkout cannot rebuild it. Another machine gets it only from a registry it was pushed to.

## Run scripts

`project lock` reads the run scripts of a project and pins what their lines name.

### Which scripts the lock covers

The lock covers the scripts in the project folder, whatever their names. Not every one of them is part of the analysis, such as an old script or a scratch one, and it should not keep the project from being locked.

- What `.gitignore` ignores is not part of the project, since a lock cannot record what the checkout does not carry.
- For what is to stay tracked in git but not be locked, `project ignore` leaves it out of the lock. Its list is committed with the lock, so everyone who has the project covers the same scripts.
- A script left out runs as one outside the project: its lines resolve, nothing is pinned, and the run says the script is not locked.

### A locked script

A script is **locked** when every line has its own pin under its own full name. A *full name* is the exact name of an overlay.

```
#DEP: samtools/1.24
#DEP: ubuntu24/r/4.4.3
#DEP: star/2.7.11b
#DEP: grch38/star/2.7.11b/gencode47-151
```

Reading the script then says which versions produced a result, and nothing is left to guess. So the lock fills in no distro, picks no version for a shorter name, and never edits a script.

### Data and the tool that built it

The last line above is reference data, a STAR index. Its name says which STAR it was built with, and that STAR is recorded with it, so the index can be rebuilt. Pinning the index pins the data alone, because STAR can use an index built by another version, though not by every version. So the STAR a script runs has its own line, and choosing one that reads the index is the script's.

### Slots

A slot pins its default and every choice it lists, because listing an overlay says the project uses it. A slot with no `default=` and no `choices=` has nothing to pin, so it does not keep a script from being locked. A value given at run time that the lock does not record is marked.

### A short line

A short line is a partial version, no version, a range, or a name that needs the distro.

```
#DEP: samtools
#DEP: samtools/1 min=1.20
#DEP: r/4.4.3
```

- `project lock` records no pin for it, and `status` and `validate` report it, even when another line's pin would fit.
- A run still resolves it, because writing short names is convenient while working.
- What it mounts can change, so it is always marked.

A run is not made strict. The promise is about a locked script (already full names), and a short line does not weaken it.

### Overlay files

A run script may name an overlay file instead of a name.

**Where a relative path points.** A file a script writes is looked for next to the script, then in the working directory. A file typed on the command line is read from the working directory. The rule is the same inside and outside a project.

- `project lock` cannot know where a run will start, so its second place is the project root.
- The lock records where the file is, relative to the project root.

**A pin verifies.** When the lock records a file, the file there must be the recorded overlay, or an accepted copy of it. When it is not, `project lock` and `project status` warn and the pin is kept. A file with no pin is mounted and marked, except a writable `.img`.

**What cannot be pinned.**

- A file outside the project, since a restore cannot own that place. It is copied into the project to be pinned.
- A writable `.img`, since it has no identity. It is frozen into a `.sqf` to be pinned. A run does not mark it, and `lock` and `validate` are where it is reported.

### A pin moves only when the user moves it

Running `project lock` again keeps the pins there are, adds one for a new line and drops the pin of a line that is gone. A newer release on the machine moves nothing. A version changes when someone changes the line, or pins it again with `project pin`.

What a locked script runs in changes only when the user asks for it.

| The user | Effect |
|---|---|
| edits a line | the new line needs its own pin |
| pins a line again | the line takes another build |
| runs `project set-distro` | the root changes |
| runs `project set-match` | other builds are accepted, or no longer |
| gives `--slot` | the slot takes another overlay |
| gives `-o` | an overlay is added |
| gives `--no-project` | the lock is left out |

### A missing overlay

A run builds nothing on its own. It is refused, and says what is missing.

## Helpers

A helper is part of the analysis, so what it mounts matters to reproducibility too. It resolves through the project's pins as a run script does. The lock does not cover it: a helper never adds a pin. Its `#DEP:` and `#SLOT:` name overlays, never files. It also loads the folder's environment, as "The environment overlay" says.

### What affects the analysis

Only the user knows which of a helper's overlays affect a result. The R version of an RStudio session does. The version of a viewer, such as IGV or Cytoscape, has little effect. So the lock pins none of them on its own.

`project status` and `project lock` suggest what could be pinned, from a history of what the project's helpers used, and the user decides. Nothing fails over a suggestion. The history stays on the machine, out of git.

Two kinds of `#DEP:` are not suggested:

- A short one, such as `#DEP: rstudio-server`, which says the version has no effect.
- An optional one, since the helper works without it.

A slot is suggested whenever it mounted an overlay, optional or not.

### Pinning by hand

The user pins with `project pin`. `project lock` keeps such pins, and `project unpin` removes them.

### A missing overlay

A helper gets what is missing, since someone is waiting for it.

- A pinned overlay is restored, that one alone, so no version is picked again.
- One that nothing pins is built.
- An optional overlay that nothing pins is never built: it is skipped when it is not installed.
- When a restore or a build goes to the scheduler, the helper stops. The helper is not chained to that job, so the user starts it again after the job has finished.
- A pinned overlay that cannot be restored stops the helper.

## exec and e

`exec` runs a command and `e` opens a shell, for looking at things and trying them out. No script is behind either one.

- Their overlays are the ones typed. These resolve through the project's pins, and anything unpinned is marked.
- The container root is the project's.
- Nothing is pinned or suggested from what they use.
- Nothing is built or restored: a missing typed overlay refuses the command.

### Autoload in e

`exec` loads no environment of its own accord. `e` loads the environment of the folder it is in, when the command names none.

| In the folder | What `e` loads |
|---|---|
| a writable `.img` environment | the `.img`, with the `env.sqf` under it |
| no `.img` | `env.sqf`, read-only |

- For what `e` loaded by itself, a changed or missing pinned `env.sqf` only warns, since `e` is for interactive work.
- An environment the user names behaves in `e` as in `exec`, as "The environment overlay" says.
- The autoload can be turned off.

## In short

| | Run script | Helper | `exec` and `e` |
|---|---|---|---|
| used for | upstream analysis, as a job | downstream analysis, interactive | a command or a shell |
| covered by the lock | yes, unless ignored | no | no |
| what is pinned | every line, by `project lock` | what the user picks from the suggestions | nothing |
| a short line or name | reported and marked | not suggested | marked |
| a slot | default and every choice | the chosen overlay is suggested | none |
| overlay files | in `#DEP:`, `#SLOT:` and typed | added with `-o` only | typed |
| the folder's environment | only when named | loaded, and held to its pin | loaded by `e` alone, which only warns |
| `optional=true` | not allowed | skipped when not installed | none |
| a missing pinned overlay | refused | restored | refused |
| a missing overlay, not pinned | refused | built, unless optional | refused |

## Restore and registries

The lock records where a pinned overlay can be fetched: a registry that already holds it, and the project's own once published. A location is recorded only when the overlay was confirmed to be there.

**Restore** makes a machine match the lock. It fetches each missing overlay where it can, and otherwise rebuilds it from the recorded sources. It picks no version again.

**Publishing.** A project chooses where it publishes and who may pull from there, and both go into git. `project registry push` publishes only what a valid lock pins, builds nothing, and refuses an overlay that may not be shared with that audience. A published environment is how a frozen one reaches another machine.

**Cleaning up.** `project registry gc` removes what the lock no longer pins. An older commit may still need what is removed, so it can be told to keep what the git history pins.

## Checking and over time

**Checking.**

- `project status` shows what is not pinned.
- `status` and `project lock` warn about a pinned file that has changed, and suggest what helpers used.
- `project validate` checks that the lock is complete, that it agrees with the scripts, and that every pinned overlay is on the machine. It can be told to check the lock alone.

`validate` is the check to pass before a project is shared.

**Over time.** A newer CondaTainer reads an older lock. An older one refuses a newer lock and does not guess. The promise starts at the announce or 1.0.
