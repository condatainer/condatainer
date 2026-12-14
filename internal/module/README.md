# internal/module

A module name, such as `samtools/1.22` or `grch38/genome/gencode`, and a dependency on one: its version family and range.

## Imports

- It imports only `utils` and the `artifact` root, which holds the type, so every layer can import it: `build/recipe`, `catalog`, `artifact/key`, `store`, `registry`, `project`, `runtime`.
- It is not under `runtime`. A name is the identity of an artifact everywhere: an index key, a pin key, a store path, a registry repository.

## Names and dependencies

- `Normalize` folds `name=version` and `name--version` into `name/version`. Index keys use this form, so a second implementation would make one string resolve two ways.
- A trailing `@<identity>` survives. `@` separates a name from an identity and never a version.
- `ParseDep` reads a dependency in its `#DEP:` form, `name/version min=floor max=ceiling type=app`, which `Dep.String` writes. The build passes dependencies on as that text.
- `type=` says which type of overlay a name may mean: `os`, `app` or `data`. A name is tried as written before the distro is added, so an app can otherwise answer a name meant for the OS.
  - It takes one value. `env` is not one, since no line asks for a snapshot by name.
  - `type=data` takes no range, since a data version is not a release.
  - A build recipe takes none. Its `#DEP:` names its distro, so there is nothing to guess.
  - `Dep.Key` leaves it out. It controls how a line resolves and is not part of a pin.
- `ParseDep` takes the last path component as the version, so a template dependency keeps its token there.
- `CheckName` holds the character rule. Parts are letters, digits, `.`, `_`, `-` and `+`, each starting with a letter or a digit, and the first with a letter. No part holds `--`, which separates parts in a file name.
  - No part holds `..`, which separates the ends of a range in a `#VAR:` condition.
  - The first part names a tool, a distribution or a genome. A later part may be a version, such as `2.7.11b` in a data name, so it may start with a digit.
  - `+` is in the set for a semver build part, as in `1.2.3-rc.1+build.5`.
- The rule is checked where a person writes a name: a header, through `Name` and `Version`, and a declaration or a command-line name, after `=` and `--` are folded.
  - `ParseDep` does not check it. It also reads installed names and the text the build passes on, and an image built before the rule must keep running.
- A version admits any version that shares it as a dot-component prefix. `17` admits `17.0.18`, the family match conda gives a bare `=17`. It is never a bound.
- `min=` is an inclusive floor and `max=` an inclusive ceiling, and `max=` admits its own family: `samtools/1 min=1.10 max=1.25` admits 1.10 through 1.25.x.
  - The family rule does not depend on what exists, so a `max=` alone cannot stop at one version: `samtools max=1.22` gives `1.22.1` when it exists. Write `samtools/1.22` for exactly `1.22`.
  - A bound outside the version's family, or a floor above the ceiling, admits nothing. `CheckRange` refuses it, so a reader never accepts a range that matches nothing.
  - A bound admits only versions that start with its letters, and a leading `v` is not a letter. `r204` and `999` are not one numbering, so `min=999` does not admit `r204`.
  - `min=` and `max=` start with the same letters, since a range of two numberings admits nothing. `min=190 max=r204` is refused when the line is read.
  - `max=` ships with `min=`. An option added later is refused by every older client, so a ceiling added later would stop those clients building any recipe that used it.

## Completing a name

- One function, `Complete`, turns what a person or a script wrote into one name, over pools of candidates: what is installed, what the recipes offer, what a project pins, a slot's choices. One name must not resolve two ways by who asked.
- It tries the name as written, and then under the distro once that came up empty. Using the name as typed is not a guess. Prepending a distro is.
- Each of the two goes exact, then app, then os. Every pool answers a step before the next step starts, so an installed release never beats an offered one a step earlier.
- A version written in full is exact when it exists and `min=` and `max=` admit it, so `samtools/1.22 min=1.10` is `1.22`, not `1.22.1`. A pool is asked for the name with no range.
  - It is exact only when it exists. With only `1.22.1` listed, `samtools/1.22` completes to `1.22.1`, with a range or without.
- A bare or partial name completes only to a version that starts with a digit, or a `v` and a digit, and the name has at most three parts: `samtools/1.24`, `ubuntu24/r/4.6.1`.
  - A `min=` or `max=` that starts with letters also lets the versions with those letters complete: `fermi2 min=r199` reaches `fermi2/r204`. Writing the letters is how a person says that lettered releases are meant.
  - Without such a bound a lettered version is reached only when written in full. A distro has children such as `base` and `xfce4`, so a bare `ubuntu24` is still not found.
  - A bound's letters must equal the version's, so `min=r199` never reaches `1.2` or `base`.
  - Limit: a bound that spells a distro's child in full completes to it, so `ubuntu24 min=base` reaches `ubuntu24/base`. A range on a distro is never written by accident, and the result is the child it names.
  - One rule picks from what is installed, offered and listed by conda, so what a build installs is what a run finds.
  - A name that ends in a label, such as `grch38/genome/gencode`, resolves only when written in full. Sibling entries there are alternative sources, not versions.
  - An exact name always resolves, whatever its last part.
- A range reaches what a partial name reaches, and drops what it does not admit.
- The newest app candidate is safe to pick, because an app's candidates are the same tool at different times.
- A bare distro name has no versions, so it is not found instead of guessed.
- Completion follows the name alone and opens no image. A caller that must filter candidates, as by type, gives each pool a function, asked only for a candidate whose name matches, newest first.
  - Each pool has its own, since each reads a type from a different place.
  - The type is never guessed from the name's shape, since a site may name an OS without a distro, or an app under one.
  - It filters and keeps the order. Another type never stands in.
- The distro and the pools are parameters, never ambient state, so a name means the same thing for every caller.

