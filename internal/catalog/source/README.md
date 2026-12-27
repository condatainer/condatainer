# internal/catalog/source

Checks the files of a source, writes its index and lays out its headers, for its author. The `source` commands call it.

## Decisions

- It is a subpackage of `catalog` because it needs the helper and run script readers, and those import `catalog`.
  - `catalog` cannot import them without a cycle, so the code that reads every kind of file sits below it.
- Nothing at runtime imports it. `create`, `run` and the helper commands never read a source this way.
- The kind of a file comes from the path as it is typed: a `recipes` folder in it is build, and a file directly in a `helpers` folder is a helper. A source root, a folder that holds `recipes/` or `helpers/`, gives both.
  - The folders above what was typed are never looked at. The current folder does not change the answer, and a source below a folder named `recipes` is not taken for a recipe.
  - Any other path takes `--kind`, and is refused without it. A guess would read a script with the wrong reader and report problems that are not there.
- A problem is a finding, so one run reports every file. A file that cannot be read stops the check.
- The readers decide what is a problem. Lint adds only what a reader does not say:
  - A list against its `sort=`, two recipes that build one module, and a `#MIN_VERSION:` against what the file writes.
  - The `#!` line of a helper or a run script, which their commands refuse outside the reader.
  - A script recipe's `#!` line that is not bash. It is a warning, since a build runs bash whatever the line says, and a recipe needs none.
  - A `#DEP:` the build would refuse, since the type comes from the path.
    - A file named on its own, with no `#TARGET:`, `#TYPE:` or `.def`, is left to the build. Guessing its type would report problems that are not there.
  - A backslash after a `##` note with a comment line below. It is a warning, since the file reads as written.
  - A module name no registry tag can hold, since `push` would refuse it only after the build.
    - An OCI tag holds 128 characters. The registry's own tag function decides, so the limit is written once.
    - Every recipe is measured as a `noarch` equivalence tag, the longest, so lint is never looser than `push`.
- What a reader warns of, such as a header after the block, is a finding of severity warning. It never changes the exit status.
- A source's own policy is not here. A rule is lint's only when it is good for every source.

## Old names

- Lint reports an old name from the tables, and drops what the reader says of the same line, so each is said once with its fix.
- A retired name is always an error, since a reader refuses or skips it.
- A deprecated name is a warning, so a source keeps passing until it has to change. `--level deprecated` is optional cleanup.
- `--level` sets the report and `--fix` together, so `--fix` never rewrites what the check passes.
- A name with no new one is never rewritten. A person decides what replaces it.
- `source index` checks at the default level.

## The minimum version

- Lint works the value out from the readers' change tables, so an author never does.
- A higher value is kept, since a script body may need more than its headers say.
- A helper's new header asks for no minimum, since an older client skips it and the script can fall back. Lint warns instead, so the author writes the fallback or raises the value.
- A helper's renamed header does ask for one. An older client would lose what the old name gave it.
- `--fix` renames before it works out the line, since a new name raises the minimum.
- The line goes first in the block, so an older client reads it before any rule it does not know.

## Index

- The index is written from the same read as the check, so a file is read once and a reader warning is reported once.
- A source with an error gets no index. A warning does not stop it.
- The entries are the `recipe.Entry` and `helper.RemoteScriptEntry` the clients decode, so the writer and the readers cannot disagree on a field.
- Both indexes are always written, with an empty member when a source has no recipes or no helpers.
- A file already holding the same document is not rewritten, so an unchanged source makes no commit.
  - The `.gz` is compared by what it decompresses to, since a newer Go may compress the same text to other bytes.
- The plain `.json` is for the source's git history. No client reads it.
- Keys are sorted, an object is on several lines and a list on one, so one change to a list is one changed line.

## Update

- The versions of a file follow their source with no review, so a run is built to leave a file alone when in doubt.
- A line that fails is left as written and the others go on, so one bad host does not discard the rest.
- A target says what the line edits, and nothing is found by a bare name.
- One word of a header changes, and `default=` with it. The layout is the author's.
- A rewritten file is linted, and a change that leaves an error is not made.
- A file edited during the run is not written, and its lines count as failed. A run waits on many hosts, so an author may save in between.
- Files are written at the end, so a stopped run writes nothing and `--dry-run` reports what a run writes.

### What is written

- Only letters, digits and `._+~-` are written from an upstream, since a value goes into a script that runs.
- A value that holds `..` is not added, since `..` marks a range.
- A range stays a range. Runs of three or more are written as one.

### Removing

- A list follows its source, since a build of a version that is gone fails.
- More than 3 values gone at once, or all of them, refuses the line. A broken `regex=` or a bad reply looks the same.
  - `source=dep` reads the source's own files, so it may drop more than 3.
  - It is still refused when none of the listed values is offered, since a name written wrongly looks the same.
- New values that do not look like releases refuse the line: a name with no digit among numbered ones, or a whole number far above the rest.
- So do more than 10 new values at once, or more than are listed, since a loose `regex=` over a changed page gives many.
  - `--max-new` sets the 10, since how many releases pile up depends on how often a run is made.
  - A named `regex=` passes only whole versions, and `source=dep` reads the source's own recipes, so neither has a limit.
- `min=` and `max=` read as they do on `#DEP:`, so `max=2` admits 2.1.
- `keep=N` holds the newest N versions, for a tool that releases almost daily. Its list would grow without end, and few ask for an old version.
  - What leaves the list this way is not gone from the source, so it is no warning and no loss, as with `min=`.
  - The list is cut after the downloads have answered, so a version whose file is not there yet does not cost an older one.
  - The option is here and not on `#PH:`, since only this command needs it and a client ignores the header.

### Downloads

- A value is added only when every link of the file that holds its placeholder answers. A release is often announced before its files.
- A link with another placeholder or a variable is not asked for.

### `source=dep`

- A `#PH:` axis is filled through the `#DEP:` lines that use it. A slot takes what is built under the name in its `choices=`.
- A slot with a line per distro fills each line from that distro's recipes, as `<distro>/<name>`.
  - Only `source=dep` fills it, since another source says nothing of which distro has a release.
  - A line that cannot be filled fails alone, so one distro does not hold back the others.
  - An `#AUTOUPDATE:` that filled any distro does not count towards every line failing, so one missing recipe does not fail a run in CI.
  - A line for a new distro is written by hand.
- A recipe is matched by the module name it builds, so its file name and its `#PH:` names do not matter.
- The name is matched as written. The default distro is not added to a short name, so `r` does not find `ubuntu24/r`. A `distro=` line names its own.
- It reads every recipe of the source, whatever paths were given, and writes only the files named.
- The source is what holds the `recipes/` or `helpers/` folder in the path as typed. No folder above it is searched.
  - Without one the line fails, since a partial set of recipes would remove values.
- A recipe that cannot be read fails the line, since what it offers would read as removed.
- A slot's downloads are not asked for again, since a recipe's own line asks before it lists a version.
- These lines run after the others, and again while a list changes, at most five times.

### `--check`

- It reads only the `#AUTOUPDATE:` lines, and the file's reader for what a line can target. The rest of a file is lint's.
- It asks no upstream, so an outage never fails a change to a source.
- A target that cannot be rewritten safely is an error here:
  - A list with no `sort=`, since where a new value goes is not known.
  - A `#PH:` axis on several lines, a `#SLOT:` of two modules, and two `#DEP:` of one name.
  - A `#DEP:` filled from `#PH:`.
- A `git` query is a URL. `git` reads other spellings as an option or as a command to run.

## Format

- It changes layout only. The result is read again, and a key whose lines differ in order, words or note is a bug, so nothing is written.
- The groups, the order of the options and the break are tables in `format.go`. They are a style, not what a reader accepts.
- It cuts a header into words and the blanks between them, with the scanner's own quote and continuation rules.
- It aligns a run of next-door lines of one key: the options start in one column. A wrapped header is in its run.
  - Only the blanks after the name are set. The blanks between options stay as written.
  - A key that another key separates is two runs, so `#DEP:` lines apart do not line up, and `#DEP:` and `#SLOT:` never do. A line is never moved to join runs, because a slot mounts where its line is.
  - It is not a flag. A site that wants another style does not run `source format`.
- A trailing `##` note follows its line after two blanks, and is not aligned. Aligned notes move with the longest line, and a long list pushes them off the screen.
- A header with a list (`values=` or `choices=`) and a note puts the note on a line of its own after the list, which a continuation line allows. A note after a long list could not be seen.
- A header is joined from its continued lines first, so a line wrapped by hand and one that was not give the same result.
- A `#` comment above a header or a native directive moves with it, since a comment is about the line below it.
  - A comment set off from the first header by a blank line is the file's, and stays at the top.
  - A comment after the last header stays with the code, set off from the headers by one blank line.
  - A comment that describes several headers stays with the one below it. The formatter cannot know how far it reaches.
- A header that cannot be read, such as a continuation that does not continue, leaves the file as it is, with one warning that names the file. `source lint` says where and why.
  - The warning does not change the exit status. Only `--check` finding a file to change does.
- A file keeps its line endings and its mode. A run script has no layout, so `--kind run` is refused.
