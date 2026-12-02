# internal/utils

## Imports

- `utils` imports no other condatainer package, so any package may import it.
- Parsers of text conventions that many packages share live here: versions and header lines. Durations and memory sizes are in `utils/units`.
- Module names are not here. A name is the identity of an artifact, with rules of its own, so it is `internal/module`.
- A reader that needs a package's own rules stays in that package. Recipes are `build/recipe`'s, build rules are `build`'s.
- A group of parsers with a rule of its own is a subpackage of `utils`, which imports no other condatainer package either.

## Names

- Every name check lives here, so two readers cannot drift apart on one rule.
- `IsName` is the one rule for a name an author declares: an option, a `#PH:` axis and its `{name}` token, a `#SOURCE:`, a slot, a group, a short name and a helper parameter.
  - A name is kept as written. Nothing changes its case, so no two names can meet as one, and upper case is allowed.
  - It starts with a letter, so a name that becomes a variable, a parameter or `$CNT_BUILD_SRC_<name>`, is one a shell can read.
- `IsVariableName` is a shell variable an author or a manifest gives: an `#ENV:` name, a slot's `env=`, and an artifact's recorded variables.
- A module name is not here. Its parts, versions and `--` are `internal/module`'s rule.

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
  - One warning names all of a file's ignored lines.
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

## Versions

- `CompareVersions` decides which version is newer everywhere a version is picked: a module's release, and a tool such as Apptainer or fuse2fs. Its cases are in `testdata/versions.json`, which cnt's scripts read too, so the two cannot disagree about the newest version.
