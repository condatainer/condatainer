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
