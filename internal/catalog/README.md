# catalog

Resolves a module name to a recipe.

- It is a getter and a name solver. It never builds, never chooses and never talks to conda.
- A caller decides what to do with a result.
- A collection is a directory or a URL holding `recipes/`, `index/`, `helpers/` and a `source.json` descriptor.
- Configured sources are ordered, and the first match wins, like `PATH`.

## The boundary

- Conda is absent. A name no source provides is not an error. It comes back with a nil entry and its constraint intact, for the caller's conda fallback.
- Nothing pre-solves conda. Micromamba solves against the whole environment, and a second opinion could only agree or be wrong.
- The scheduler is absent too. Recipes read normalized `$NCPU` and `$MEM`, which the scheduler package produces.
- `catalog` and `scheduler` never import each other. `build` and the commands import both.
- `catalog` never imports `config`, which imports it to open the recipe sources.

## Resolving a raw name

- `Lookup` needs an exact index key. `SolveName` extends that to what a person types: a bare name, a partial version, or a missing distro prefix.
- It tries `raw` as given, then `distro/raw` once the first came up empty. Using the name as typed is not a guess. Prepending a distro is.
- Each attempt stops at the first of three steps: a complete module (an exact key, or a template with its placeholders filled), the app pool, then the os pool.
- Installed beats a catalog lookup entirely. When `have` answers, the catalog is never consulted, so an overlay keeps resolving after its recipe moved or was dropped.
- The caller picks the rule by what it passes as `have`. Lookups that use an overlay (`load`, `exec`, `run`, helper `#DEP:`) pass what is installed. `create` passes what is installed too, so a bare or partial name takes an installed version, and `--latest` passes nil for the newest.
  - A flag decides it, not the kind of tool: nothing in the catalog tells a CLI tool, where an installed version fits, from an editor, where the newest is wanted.
- A template's own index key names a family, not a module. `SolveName` never returns one, so a caller that needs a module cannot mistake it for one.
  - `SolveNameOrFamily` returns it, with `IsFamily` true, for a caller that can ask which variant is wanted. `create` is the one.
  - A module always wins: the key is tried only after the module steps, with and without the distro, found nothing.
- The newest app candidate is safe to pick, because an app's candidates are the same tool at different times.
- An os candidate is only a template's own declared version list. Its second component names a different app, not a version.
- Data gets no autofill. Sibling entries under `grch38/genome` are alternative sources, not versions, so comparing them would compare arbitrary strings.
- Completing a name over what is installed reads the name alone and opens no image.
  - A bare or partial name reaches an installed version only when that version starts with a digit, and the name has at most three parts: `samtools/1.24`, `ubuntu24/r/4.6.1`.
  - A name that ends in a label, such as `grch38/genome/gencode`, or that has more than three parts, resolves only when written in full. `grch38/genome` finds nothing.
  - An exact name always resolves, whatever its last part. A version without a digit first, such as `devel`, is reached by writing it in full.
  - The check is a name test and not a read of the overlay's type, so it costs nothing at launch.
- A bare distro name has no versions. `create ubuntu24` reports not found instead of guessing.
- `have` and `distro` are parameters, never ambient state, so a name means the same thing for every caller.
- The architecture rides on the context, defaulting to this machine. A plan for another machine sets it once, and every lookup under that plan must serve the same lists, which a parameter on each call could get wrong.

## Recipes

- A build recipe's headers are one struct, `buildHeader`. A header it has no field for is refused, a run script's or helper's header included, so a typo is never dropped.
  - The resource headers and `#AUTOUPDATE:` are passed over: the scheduler and cnt's updater read them from the same file.
- Every rule one file can decide is checked when it is read, across its lines too. A bad recipe is one thing: a directory source skips it, and a build never meets one.
- The `#DEP:` type rules are the exception, and live in the build. A recipe's type comes from its module name and file format, which a source's layout puts in the recipe's path, and a recipe embedded in an artifact is read without its path.
- A `{name}` in a header is filled from `#PH:`, and one with no axis is refused. `{prefix}` is filled only when an image is loaded, so only an `#ENV:` line takes it.
- The fill is text, in the headers and the script alike. A `${name}` for an axis is refused anywhere, since the fill would silently change the shell variable.
- Nothing lints a near-miss glued version such as `star2.7.11b`. A data dependency's name is often several components deep, and requiring all of it to reappear would false-positive on ordinary compact naming.
- Expanding a template leaves `Text` alone. `Expand` sets `Rendered`, the copy a build runs. `Text` is what an artifact embeds, so every variant shares one recipe digest, told apart by the recorded placeholder values.
- Placeholder key order is not stored. It derives from the `#TARGET:` token order. Value order is stored, because it is the order a person is offered the values in.
- A template match is not a wildcard. Names match the declared `#PH:` values, and only an explicit `*` is permissive. A half-filled name determines nothing.
- A value list is never sorted. It keeps the order written, and a range `lo-hi` counts in the direction written.
- `sort=` declares the order a list keeps. The reader takes any order, since order changes nothing that is built or resolved, and lint checks it.
- The default offered for an axis left open depends on what the axis is.
  - A tool's version, an axis a `#DEP:` uses as one, offers the newest installed version its list admits, else `default=`, else the newest listed. A bare tool name on the command line resolves the same way.
  - Every other axis offers `default=` alone. An annotation release or a read length has no answer the tool could pick, so without `default=` it must be answered, and `--yes` refuses it.
  - The first value is never a default, so the order of a list changes nothing that is chosen.
- A `#PH:` value fills a token in a name, so it follows the character rule of a name's part.

### `#PH:` per architecture

- `arch=` on a `#PH:` gives an axis its own list for each machine. An axis without it has one list, for every machine the recipe builds for, and never changes which those are.
- With `#SOURCE:` lines, they decide where the recipe builds and `#PH:` only narrows it per version, so a `#PH:` line names only machines they build for.
- Without `#SOURCE:` lines, the `#PH:` lines written with `arch=` decide. A recipe that installs from conda or npm has no download line, and still needs to say where a version works.
- `#PH:` never makes a recipe `noarch`. That describes the content, which only a file the recipe downloads can vouch for.
- `arch=` on `#PH:` says which machines can build a version, not what the content is. A `noarch` recipe builds on every machine, so its `#PH:` lines may differ per machine and the result stays `noarch`.
- An axis written with `arch=` has a line for every machine the recipe builds for. One whose lines disagree with another's is refused, not narrowed, so a forgotten line is not a machine silently dropped.
- A source hands out its entries as one machine sees them. Every caller that reads a template's lists sees that machine's, and none passes an architecture.
- A name only another machine's list holds is `ErrUnsupportedArch`, not a miss. A miss would let a later source or the conda fallback build a version the recipe withholds from this machine.
- The index keeps the `#PH:` lines as written: under `ph`, each axis is a list of lines, each with its `arch=`, values and `default=`. One shape serves an axis with and without `arch=`, and a default stays beside its own list.
- A machine's lists are derived when a source is read, and never stored. The index is built from the recipes, never from one machine's view of them.
- One file holds every architecture, so every variant keeps one recipe digest.

### `#SOURCE:`

- `#SOURCE:` declares a file the build fetches: a name, `arch=`, and either `url=`, a download, or `prompt=`, a question put to the user. Two ways to get one file are never written on one line.
- A `url=` is an http or https link with a host, checked when the recipe is read, so a link the build could never fetch fails before any build starts.
- A URL and a prompt expand with the template. The name survives expansion unchanged, and the identity records the fetched digest against it.
- `arch=` is required: `noarch`, or `amd64` and `arm64` in Go's spelling. Vendors spell architectures too many ways for a placeholder, so each architecture's file is its own line.
- Where a recipe builds is derived from its lines, so it is stated once: the architectures every name has a line for. All lines `noarch` make the result `noarch`. With no line, the `#PH:` lines written with `arch=` decide, and without those it builds anywhere.
- A name's lines never share an architecture, so which line applies never depends on order. A name with lines only for other architectures is an error, not an unset variable.
- `Recipe.Prompts` is the asked sources for the machine, in declaration order. Answers split by count alone.
- A definition declares no `#SOURCE:`, because nothing would fetch it.
- The header is a comment, so changing a URL moves no key. Only the bytes it served can, through the recorded digests.

### `#ENV:`

- `#ENV:` names its variable first and takes `value=` and `desc=`, the shape of every other named header, so no first word has to look like an option.
- The description is `desc=`, not the `##` note, since no program reads a comment.
- The `.env` beside a writable overlay keeps `NAME=value  ## note`. It is a user's file, not notation.

### `#TEST:`

- `#TEST:` is a text header, one shell command per line, kept with its quoting as written.
- `{prefix}` is filled only when an image is loaded, after every test has run, so a test reads `$CNT_BUILD_PREFIX`.
- The header is a comment, so adding or rewording a test moves no key.
- A definition declares no `#TEST:`, because apptainer builds it and nothing would run one.

## Sources

- A downloaded file skips the cache. The cache holds indexes, where a stale one beats none. A script is fetched to be installed, so `ReadFresh` returns what is served now or fails.
- An unreachable source keeps its place. Dropping it would let first-wins promote the next source's recipes while the build looks normal.
  - It stays in the list carrying its error. Lookups skip it and the caller reports it once.
  - A catalog where every source failed is empty, not an error.
- A directory source skips a recipe that does not read and keeps the rest. Each recipe is read on its own, so one file's error says nothing about another.
- A skipped recipe keeps its names claimed. A lookup of one returns the recipe's error, and no later source and no conda fallback answers for it.
  - A template claims every name its `#TARGET:` fits, with any value, and the bare family name. `#TARGET:` is read alone, so a template whose other headers are broken still claims.
  - A template whose `#TARGET:` cannot be read claims by its file name without `-template`.
  - An installed overlay still resolves past it, since it runs without its recipe.
- Only an HTTP source has an index or a cache. A directory source reads its files, which are authoritative and free to stat.
- A client reads only `index/recipes.json.gz` and `index/helpers.json.gz`. The index exists for a fetch, so it is compressed once when it is written, whatever the host.
  - A source may keep the plain `.json` beside it, as cnt does, so its git history shows each change. No client reads it.
- An entry stores what a lookup needs without fetching the recipe, and nothing derivable.
  - A recipe is a template when its `#TARGET:` has a token, so `is_template` is not stored. A variant keeps its target as written and is not a template, so the flag stays a field set when an entry is read.
  - `type` is stored only when `#TYPE:` changes what `DeriveType` gives. Otherwise it is derived when the entry is read, by the function the recipe reader uses, so there is one rule.
  - A lookup needs the type without the recipe: only an app answers a bare name, and `min=` on a data dependency is refused from the index.
  - `env` names the variables the `#ENV:` lines export, without their values. A slot that requires variables can then offer an overlay that is not installed.
- A remote source skips nothing. Its index is built ahead, and a recipe is read only when a build fetches it, so a bad one fails that build alone.
- A stale index beats a failed fetch. An expired entry with no route out is served with a flag set. That is a compute node, not an error.
- A private HTTP source is one read with a token, tested on GitHub's raw host only.
  - No token on a private repository gives 404, as does a wrong URL. A bad token gives 401, retried once without it, and a refusal after that is reported as the token's.
  - A host outside the host table is tried with the standard Bearer scheme.
  - The cache is keyed by URL, with files `0600` in `0700` directories.
- The selected source owns its registry.
  - `source.json` may declare one OCI `registry` and an `audience`. Push and pull use the same one.
  - A build keeps the exact source that won first-match lookup and tries only its registry.
  - A pulled artifact must match the equivalence key derived from that same recipe before it is installed.
  - An invalid descriptor disables its registry without hiding its recipes.

## Invariants worth not breaking

- There is one spelling of a name. `utils.NormalizeModule` decides it, and index keys use that form. A second implementation would make one string resolve two ways, and the same holds for `CompareVersions`.
- The two source backends must return identical entries for the same collection. A test builds one on disk, serves it over HTTP and diffs the results. That test is the contract.
- Every format a source serves carries a required `schema_version`: `source.json` and both index files.
  - An index wraps its entries in an object, since a bare object keyed by name has no room for a version.
  - A version this build does not read is refused, and a newer one says to update.
  - A key a reader does not know is ignored. The version rises only for a change an older reader would misread.
- The caller owns the cache directory and TTL. The package owns everything inside it.
