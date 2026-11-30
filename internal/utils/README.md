# internal/utils

## Imports

- `utils` imports no other condatainer package, so any package may import it.
- Parsers of text conventions that many packages share live here: versions, header lines and module names. Durations and memory sizes are in `utils/units`.
- A reader that needs a package's own rules stays in that package. Recipes are `build/recipe`'s, build rules are `build`'s.
- A group of parsers with a rule of its own is a subpackage of `utils`, which imports no other condatainer package either.

## File lock

- `AcquireFileLock` is an `fcntl` lock, not `flock`, because Apptainer uses `fcntl` on a mounted ext3 image.
  - `flock` conflicts with an `fcntl` lock only on filesystems that fold the two together. NFSv3 does, NFSv4 does not.
- A running `.img` is left to Apptainer, which locks it itself. Only `.sqf` and `.sif` are locked here.
- A write lock opens `O_RDWR`, because an exclusive `fcntl` lock needs a writable descriptor. An image with its write bit cleared is therefore protected.
- A shared lock opens `O_RDONLY`, so a protected image can still be read.

## Header lines

- `ScanAnnotations` is the one place a `#KEY: value ## note` line is tokenized. Recipes, user scripts, helper scripts and project scanning all read through it, so a key means the same everywhere.
- A package owns the meaning of its own keys. This package knows the shape of a line and nothing about what a key does.
- Only the header block declares: the leading blank and comment lines, up to the first line of code. A later line is ignored and warned about, never silently dropped.
  - A recipe that writes a job script in a heredoc declares nothing of that script's.
  - Schedulers read their directives the same way, and `HeaderEnd` is the one place the boundary is decided.
- A value ends at the first `##`, which starts a comment. A single `#` is part of the value, so a URL fragment or a colour code survives.
- An upper-case key keeps prose out: `# note: rerun weekly` is a comment, `#DEP: star/2.7.11b` is a declaration.
- Scheduler directives are not annotations. `#SBATCH --time=01:00:00` has colons in its value, so they are matched by prefix and handed to the scheduler packages verbatim.
- `StripComments` is what the keys hash. It removes whole-line comments only, since a trailing `#` may belong to shell (`echo "a # b"`, `${v#pre}`). It never touches what is stored or what runs.
- A flag header is on when its line is present. `Flag` accepts no value or `true`, so `false` cannot read as on.
- `SplitOptions` reads the `name=value` options after a header's value: `#DEP: star optional=true`.
  - Only a header listed in `headerOptions` takes options. `=` is common in other values (`#ENV: NAME=x`, `#PARAM: KEY=default`, a URL query), so every other header is read as written.
  - The first word is always the value. Options start at the first later word shaped `name=...`, and every word after that must be an option.
  - A boolean is written `name=true`. Quotes are not special, and a `##` ends the value even inside quotes.
  - The reader names the options it accepts. An option it does not name is unknown.
  - `#NCPU:`, `#MEM:`, `#TIME:` and `#GPU:` take the names of slots as options, which only the reader knows, so each reader passes them in.
  - The recipe scripts read no options, so this is the only parser of them.
- `ParseValueList` reads a helper's `#VALUE:` list. A comma sorts newest first, a pipe keeps the order written, `*` is always last, and `values[0]` is the default offered.

## Module names

- `NormalizeModule` folds `name=version` and `name--version` into `name/version`. Index keys use this form, so a second implementation would make one string resolve two ways.
- A trailing `@<identity>` survives. `@` separates a name from an identity and never a version.
- `ParseDep` reads a dependency in its `#DEP:` form, `name/version min=floor max=ceiling`, which `Dep.String` writes. The build passes dependencies on as that text.
- `ParseDep` takes the last path component as the version, so a template dependency keeps its token there.
- `CheckName` holds the character rule. Parts are letters, digits, `.`, `_`, `-` and `+`, each starting with a letter or a digit, and the first with a letter. No part holds `--`, which separates parts in a file name.
  - The first part names a tool, a distribution or a genome. A later part may be a version, such as `2.7.11b` in a data name, so it may start with a digit.
  - `+` is in the set for a semver build part, as in `1.2.3-rc.1+build.5`.
- The rule is checked where a person writes a name: a header, through `Module` and `Version`, and a declaration or a command-line name, after `=` and `--` are folded.
  - `ParseDep` does not check it. It also reads installed names and the text the build passes on, and an image built before the rule must keep running.
- `CompareVersions` decides which version is newer everywhere a version is picked. Its cases are in `testdata/versions.json`, which cnt's scripts read too, so the two cannot disagree about the newest version.
- A version admits any version that shares it as a dot-component prefix. `17` admits `17.0.18`, the family match conda gives a bare `=17`. It is never a bound.
- `min=` is an inclusive floor and `max=` an inclusive ceiling, and `max=` admits its own family: `samtools/1 min=1.10 max=1.25` admits 1.10 through 1.25.x.
  - A bound outside the version's family, or a floor above the ceiling, admits nothing. `CheckRange` refuses it, so a reader never accepts a range that matches nothing.
  - `max=` ships with `min=`. An option added later is refused by every older client, so a ceiling added later would stop those clients building any recipe that used it.
- `ScriptDependencies` reads a script's `#DEP:` lines with that grammar. A name is normalized, and an overlay path (`IsPathDep`) is kept as written.
- `run`, `create --needed-by` and a build all read through it. What a dependency may be is each caller's rule: a running script may name a path, and a build may not.
