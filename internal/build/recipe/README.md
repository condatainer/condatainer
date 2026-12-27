# build/recipe

Reads one build recipe file: its headers, the checks across them, its `#TARGET:` template and its expansion.

## Imports

- It imports only leaf packages, so any reader of a recipe can import it without a cycle.
  - `catalog/source/autoupdate` is one. It imports only `notation`.
  - `scheduler/jobrequest` is one: the recipe embeds its `Resources`, and it never leads to `scheduler`, so `catalog` still never depends on `scheduler`.

## Headers

- A build recipe's headers are one struct, `buildHeader`. A header it has no field for is refused, a run script's or helper's header included, so a typo is never dropped.
  - `#NCPU:`, `#MEM:`, `#TIME:` and `#GPU:` are `jobrequest.Resources`, one line each and no condition. The native directives, such as `#SBATCH`, are not headers, and only the scheduler reads them.
  - `#AUTOUPDATE:` is `autoupdate.UpdateHeader`, embedded as an ignored part: accepted and not read.
- Every rule one file can decide is checked when it is read, across its lines too. A bad recipe is one thing: a directory source skips it, and a build never meets one.
- Every problem of a recipe is reported at once.
  - A check across lines is left out when a line it reads did not read, so one mistake is not reported twice.
- The `#DEP:` type rules are the exception, and live in the build. A recipe's type comes from its module name and file format, which a source's layout puts in the recipe's path, and a recipe embedded in an artifact is read without its path.
- A script that never reads `$CNT_BUILD_PREFIX` would build no files. `CheckBuildable` refuses it, and `Parse` does not: a recipe embedded in a built artifact is read for its identity, and that build wrote its files, perhaps through a script it calls.
  - A directory source and the build call it, so a bad recipe is skipped and a build never meets one.
- A placeholder is written `{{name}}`, filled from `#PH:` or `#VAR:`, and one that neither declares is refused. Two braces keep it apart from a shell `${name}`, a single brace and `{prefix}`, which the fill never touches.
- A single-brace `{name}` in a header is refused, so a placeholder written with one brace is not left as text.
- `{prefix}` keeps one brace. It is filled only when an image is loaded, so only an `#ENV:` line takes it.
- The fill is text, in the headers and the script alike.
- Nothing lints a near-miss glued version such as `star2.7.11b`. A data dependency's name is often several components deep, and requiring all of it to reappear would false-positive on ordinary compact naming.
- Expanding a template leaves `Text` alone. `Expand` sets `Rendered`, the copy a build runs. `Text` is what an artifact embeds, so every variant shares one recipe digest, told apart by the recorded placeholder values.
- Placeholder key order is not stored. It derives from the `#TARGET:` token order. Value order is stored, because it is the order a person is offered the values in.
- A template match is not a wildcard. Names match the declared `#PH:` values, and only an explicit `*` is permissive. A half-filled name determines nothing.
- A value list is never sorted. It keeps the order written, and a range `first..last` counts in the direction written.
- `sort=` declares the order a list keeps. The reader takes any order, since order changes nothing that is built or resolved, and lint checks it.
- A `#PH:` value fills a token in a name, so it follows the character rule of a name's part.

## `#PH:` per architecture

- `arch=` on a `#PH:` gives an axis its own list for each machine. An axis without it has one list, for every machine the recipe builds for, and never changes which those are.
- With `#INPUT:` lines, they decide where the recipe builds and `#PH:` only narrows it per version, so a `#PH:` line names only machines they build for.
- Without `#INPUT:` lines, the `#PH:` lines written with `arch=` decide. A recipe that installs from conda or npm has no download line, and still needs to say where a version works.
- `#PH:` never makes a recipe `noarch`. That describes the content, which only a file the recipe downloads can vouch for.
- `arch=` on `#PH:` says which machines can build a version, not what the content is. A `noarch` recipe builds on every machine, so its `#PH:` lines may differ per machine and the result stays `noarch`.
- An axis written with `arch=` has a line for every machine the recipe builds for. One whose lines disagree with another's is refused, not narrowed, so a forgotten line is not a machine silently dropped.
- One file holds every architecture, so every variant keeps one recipe digest.

## `#VAR:`

- A var says how a version is built, and `#PH:` alone says what is seen. It is not part of a name.
- It fills only `#INPUT:`, `#ENV:`, `#TEST:` and the script. The index carries the other headers, and planning fills them from the `#PH:` choices alone.
- Every listed value has exactly one line for each var, with no fallback line. A new version gets a value only from a range that reaches it.
  - So `source update` does not write a version that no line covers.
- A range is `low..high` with both ends included, as `min=` and `max=`. A version holds `-`, so a name's part never holds `..`.
- Only the axes a var's lines name are combined. A value that a list ending in `*` accepts is checked at expansion.
- A var nothing reads is a warning, since a misspelled `{{name}}` in the script is not refused.

## `#INPUT:`

- `#INPUT:` declares a file the build fetches: a name, `arch=`, and either `url=`, a download, or `prompt=`, a question put to the user. Two ways to get one file are never written on one line.
- A `url=` is an http or https link with a host, checked when the recipe is read, so a link the build could never fetch fails before any build starts.
- A URL and a prompt expand with the template. The name survives expansion unchanged, and the identity records the fetched digest against it.
- `arch=` is required: `noarch`, or `amd64` and `arm64` in Go's spelling. Vendors spell architectures too many ways for a placeholder, so each architecture's file is its own line.
- Where a recipe builds is derived from its lines, so it is stated once: the architectures every name has a line for. All lines `noarch` make the result `noarch`. With no line, the `#PH:` lines written with `arch=` decide, and without those it builds anywhere.
- A name's lines never share an architecture, so which line applies never depends on order. A name with lines only for other architectures is an error, not an unset variable.
- `Recipe.Prompts` is the asked inputs for the machine, in declaration order. Answers split by count alone.
- A definition declares `#INPUT:` only with a `%post`, the one section that can read the file.
- A definition's `noarch` lines restrict nothing. The OS image is never `noarch`, so it builds wherever it would without them.
- An embedded recipe is read without its path, so its reader names a definition with a `.def` ending.
- The header is a comment, so changing a URL moves no key. Only the bytes it served can, through the recorded digests.

## `#ENV:`

- `#ENV:` names its variable first and takes `value=` and `desc=`, the shape of every other named header, so no first word has to look like an option.
- The description is `desc=`, not the `##` note, since no program reads a comment.
- The `.env` beside a writable overlay keeps `NAME=value  ## note`. It is a user's file, not notation.
- `#ENV: PATH` is refused. `PATH` is built from the overlays, so the value would be recorded and never applied.

## `#TEST:`

- `#TEST:` is a text header, one shell command per line, kept with its quoting as written.
- `{prefix}` is filled only when an image is loaded, after every test has run, so a test reads `$CNT_BUILD_PREFIX`.
- The header is a comment, so adding or rewording a test moves no key.
- A definition declares no `#TEST:`, because apptainer builds it and nothing would run one.
