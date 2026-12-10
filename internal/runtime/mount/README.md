# internal/runtime/mount

Reads what a script mounts: its `#DEP:` lines, its `#SLOT:` headers and its `#BIND:` lines. Binds each slot to an overlay, and checks what the overlay provides. Holds the grammar of a bind.

## `#DEP:` and `#BIND:`

- A run script and a helper read these lines here, so one line means one thing in both.
- `RunHeader` is the part a run script's header struct embeds: its `#DEP:`, `#SLOT:` and `#BIND:` lines, read in the script's one decode.
- A helper's header struct names the line types as fields.
- A recipe's `#DEP:` is not read here. It takes a `#PH:` token and no overlay file, and is a build dependency rather than a mount.
- A `#DEP:` is a name with `min=`, `max=` and `type=`, or an overlay file kept as written. A file takes no range or type, and a name takes no token, since a script has no `#PH:` to fill one.
- A helper's `#DEP:` also takes `optional=true`. A run script's refuses it as an unknown option.
- A `#BIND:` is read as text, since a path may hold `=` or a quote. A `$VAR` is kept as written and filled in where the container starts, so a submitted job fills it in on its node.

## Binds

- Every bind is `host[:container[:ro|rw]]`: `#BIND:`, `--bind`, a configured bind and `CNT_BIND`. A user learns one form.
- `host::ro` and `host::rw` are short for `host:host:ro` and `host:host:rw`. They are expanded before any link is followed, so the short and the long form do the same.
- Apptainer's other third parts, such as `image-src=`, are refused. A data overlay exports variables that point at its files, so no image has to be mounted at a path.
- An empty host is refused, since Apptainer mounts the current directory for it.
- A comma is refused, since Apptainer reads it as a second bind.
- A variable is `$VAR` or `${VAR}`, from the environment only. There are no defaults, conditions or optional binds, since a user can compute a value and export it.
- A line is split as written and then filled in part by part. A value holding `:` or `,` is refused, so a variable never adds a part or a bind.
- An unset or empty variable is refused. Filled in as nothing, it would bind another path.

## `#SLOT:`

- Each kind reads its own struct, `RunLine` or `HelperLine`, decoded by `notation`. An option the other kind owns is refused as unknown: `group=` on a helper, `optional=` on a run slot.
- `desc=` is optional on both kinds. A slot's name is its label, and `desc=` adds to it where the name alone does not say enough.
- `default=` and each `choices=` entry name one overlay in full, or, in a run script, an overlay file. `choices=` is the menu, and what a run records is one of its entries.
  - A bare name such as `samtools` names a tool, not an overlay, and is refused when the script is read. A partial version such as `samtools/1` cannot be told from a release by its text, so it is not refused there. A slot binds it like any value, and a closed list completes it against its choices.
  - A partial name belongs in `#DEP:`, which resolves it to a release.
- `sort=` declares the order `choices=` keeps, for lint and cnt's updater. The reader checks its value only and never reorders the list.
- A slot mounts where its line is written among the `#DEP:` lines, in both kinds of script. `InHeaderOrder` sorts the files of all of them by line.
  - A project resolves its declarations sorted by key, so a project run puts them back in the written order before the slots join.
- A slot is a place, not a name. The script reads a variable, and the overlay bound to the slot sets it.
- A slot with no default must be bound, since a `#DEP:` always names an overlay. `optional=true` is the only way to leave one empty, and only a helper may write it.
- A choice can carry a short name, `choices=mouse=grcm39/genome/gencode`, which `--slot` and `default=` accept.
  - The author chooses the name, so no typed prefix is ever guessed. A prefix of a name was tried and removed, since a silent pick could mount the wrong genome.
  - Everything after parsing holds the full overlay: the default, the pins, the history, a submitted job and a condition. Only `--slot` and `default=` read a short name.
  - `=` always introduces a short name in these two options, so the old `name=version` spelling is not read there.
- A list that ends in `*` is open: the choices are offered, and any other overlay is taken too. A list without it is closed.
- A closed list completes a value against its own choices. A value that is a choice as written (its full name or short name) binds at once.
  - Completion is `module.Complete` over the choices, so a value crosses the distro as a `#DEP:` does: `r/4.4` reaches `ubuntu24/r/4.4.3`.
  - A value written under the distro also reaches a bare choice, and is bound as typed, so no other overlay of the short name answers for it.
  - Any other value takes the newest choice it admits, as a `#DEP:` admits a release: `samtools/1` reaches `samtools/1.24`, and `r` the newest `r`.
  - The list decides, not what is installed, so a partial value never fails while a choice matches it.
  - In a project, a choice the project pins wins over a newer one, so packages built against the pinned release still match.
  - A value no choice answers is refused, naming the choices, and nothing is built.
  - Reusing a past run's slots is exact. A recorded overlay that is no longer one of the choices is dropped.
- A helper's slot may have one line per distro, `distro=`, since a distro does not have a recipe for every release.
  - `distro=` is for helpers only.
  - A line's names are the OS overlays of its distro, written without it. An app of the same release, from conda or a recipe, does not answer.
  - The distro is put on the names when the line is read, so pins, history and installs take them as they take any full name.
  - A `distro=` line needs `choices=`, since the module a typed value belongs to comes from it.
  - On an open list, only a value of a module the line lists is read under the distro.
  - Each line stands on its own, so no option has to agree between the lines of a slot.
  - A slot with no line for the distro is still listed, with the `desc=` of its first line.
  - On a distro with no line, the slot is refused. It is left empty only when every line of it is `optional=true`.
  - Lists on screen show the names without the distro, as they are typed. `helper run -h` says which distro they are for.
- `min=` and `max=` bound the release a slot takes, as on `#DEP:`, for a tool slot whose versions are not all listed.
  - The default and every choice must be releases in range, checked when the script is read. A data overlay or a file has no release version, so a ranged slot cannot list one.
  - A value outside the list fits when some version of its family is in range: `star/2.7` fits `min=2.5`, `star/2.4` does not.
  - It resolves as a `#DEP:` with the range. A bound outside the value's family is left out, since a `#DEP:` refuses one and the whole family is already on its side.
  - The overlay it resolves to is checked against the range again, so a pin or a stale install outside it is refused.
- A slot follows its script in a project too. The lock pins the default and the choices, and a slot with an open list bound to another overlay mounts it unpinned, with a note.
- `group=` binds slots that must change together, such as a genome and its index, with one `--slot GROUP=SHORT_NAME`.
  - It exists because pairing a genome with an index of another species is silent and wrong. One value cannot make that mistake.
  - The group value is a short name, so every slot of a group lists the same short names and has a short name on every choice. Checking this when the script is read means a bound group always fits every slot.
  - Defaults are all given or none, with one short name. A group with a default for one slot and not another would bind half of it.
  - A group is not written with one of its slots, and if one slot is written, all are. A half-bound group is refused, and an overlay outside the choices needs an open list and every slot written.
  - A group is a condition subject matched against its short name. It has a value only when all its slots hold choices of one short name. Otherwise it matches nothing.
  - Only `run` reads `group=`. A helper's slots are mostly optional, and the dashboard fills one slot at a time, so a half-filled group would be refused there.
- A list is closed unless it ends in `*`, so a script that lists its choices is not run with another overlay by accident.
- `type=` goes with every name the slot resolves, listed or typed.
  - A value completes against the choices by name, since a choice need not be installed. The type is checked when the chosen name resolves, and no older choice is taken instead.
  - A file bound to the slot is checked against the type once it is read.
- `env=` reads the overlay's `runtime.json`. Nothing is mounted to check it.
- `bin=` looks for a command in the image's `<prefix>/bin`, the one folder an overlay puts on `PATH`.
  - An OS overlay has no prefix and installs wherever its packages do, so it is asked for by absolute path.
  - A bare name searches no other folder. A path says exactly what is required.
  - Nothing is recorded in the overlay, so the answer is always true and works for overlays built earlier.
  - Only a `.sqf` is listed.
- Two slots that list one variable in `env=` must export the same value. Otherwise one overlay would overwrite the other's variable.
- A submitted `run` job repeats each slot by exact name, so a newer overlay installed while it waits cannot change what it mounts.
- A missing overlay is built by a helper launch and reported by `run`, the same as for `#DEP:`.
- `subject` matches a condition against a bound overlay's exact name. It is a package of its own because `scheduler` reads conditions, and `mount` imports a package that imports `scheduler`.
- A plain condition value matches by whole parts, after a `/` or a `.`, so `gencode/4` matches `gencode/4.1` and not `gencode/47`.
- `regex:` marks a regular expression, which is used as written and matches anywhere in the name unless it holds `^` or `$`. A module name never holds `:`, so the prefix is unambiguous.
