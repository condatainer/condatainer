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

## Choosing for a template

- The default offered for an axis left open depends on what the axis is.
  - A tool's version, an axis a `#DEP:` uses as one, offers the newest installed version its list admits, else `default=`, else the newest listed. A bare tool name on the command line resolves the same way.
  - Every other axis offers `default=` alone. An annotation release or a read length has no answer the tool could pick, so without `default=` it must be answered, and `--yes` refuses it.
  - The first value is never a default, so the order of a list changes nothing that is chosen.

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
  - A lookup needs the type without the recipe: only an app answers a bare name, and `min=` or `max=` on a data dependency is refused from the index.
  - `env` names the variables the `#ENV:` lines export, without their values. A slot that requires variables can then offer an overlay that is not installed.
- `#PH:` lists per architecture:
  - A source hands out its entries as one machine sees them. Every caller that reads a template's lists sees that machine's, and none passes an architecture.
  - A name only another machine's list holds is `ErrUnsupportedArch`, not a miss. A miss would let a later source or the conda fallback build a version the recipe withholds from this machine.
  - The index keeps the `#PH:` lines as written: under `ph`, each axis is a list of lines, each with its `arch=`, values and `default=`. One shape serves an axis with and without `arch=`, and a default stays beside its own list.
  - A machine's lists are derived when a source is read, and never stored. The index is built from the recipes, never from one machine's view of them.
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

- There is one spelling of a name. `module.Normalize` decides it, and index keys use that form. A second implementation would make one string resolve two ways, and the same holds for `utils.CompareVersions`.
- The two source backends must return identical entries for the same collection. A test builds one on disk, serves it over HTTP and diffs the results. That test is the contract.
- Every format a source serves carries a required `schema_version`: `source.json` and both index files.
  - An index wraps its entries in an object, since a bare object keyed by name has no room for a version.
  - A version this build does not read is refused, and a newer one says to update.
  - A key a reader does not know is ignored. The version rises only for a change an older reader would misread.
- The caller owns the cache directory and TTL. The package owns everything inside it.
