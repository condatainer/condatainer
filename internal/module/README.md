# internal/module

A module name, such as `samtools/1.22` or `grch38/genome/gencode`, and a dependency on one: its version family and range.

## Imports

- It imports only `utils`, so every layer can import it: `build/recipe`, `catalog`, `artifact/key`, `store`, `registry`, `project`, `runtime`.
- It is not under `runtime`. A name is the identity of an artifact everywhere: an index key, a pin key, a store path, a registry repository.

## Names and dependencies

- `Normalize` folds `name=version` and `name--version` into `name/version`. Index keys use this form, so a second implementation would make one string resolve two ways.
- A trailing `@<identity>` survives. `@` separates a name from an identity and never a version.
- `ParseDep` reads a dependency in its `#DEP:` form, `name/version min=floor max=ceiling`, which `Dep.String` writes. The build passes dependencies on as that text.
- `ParseDep` takes the last path component as the version, so a template dependency keeps its token there.
- `CheckName` holds the character rule. Parts are letters, digits, `.`, `_`, `-` and `+`, each starting with a letter or a digit, and the first with a letter. No part holds `--`, which separates parts in a file name.
  - The first part names a tool, a distribution or a genome. A later part may be a version, such as `2.7.11b` in a data name, so it may start with a digit.
  - `+` is in the set for a semver build part, as in `1.2.3-rc.1+build.5`.
- The rule is checked where a person writes a name: a header, through `Name` and `Version`, and a declaration or a command-line name, after `=` and `--` are folded.
  - `ParseDep` does not check it. It also reads installed names and the text the build passes on, and an image built before the rule must keep running.
- A version admits any version that shares it as a dot-component prefix. `17` admits `17.0.18`, the family match conda gives a bare `=17`. It is never a bound.
- `min=` is an inclusive floor and `max=` an inclusive ceiling, and `max=` admits its own family: `samtools/1 min=1.10 max=1.25` admits 1.10 through 1.25.x.
  - A bound outside the version's family, or a floor above the ceiling, admits nothing. `CheckRange` refuses it, so a reader never accepts a range that matches nothing.
  - `max=` ships with `min=`. An option added later is refused by every older client, so a ceiling added later would stop those clients building any recipe that used it.
