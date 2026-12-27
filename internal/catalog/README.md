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
- `catalog` never imports `config`, which imports it to open the sources.

## Resolving a raw name

- `Lookup` needs an exact index key. `SolveName` extends that to what a person types, with `module.Complete` over what is installed and then what the recipes offer.
- Installed beats the recipes at each step, so an overlay keeps resolving after its recipe moved or was dropped.
- The caller picks the rule by what it passes as installed. `create` passes it, so a bare or partial name takes an installed version, and `--latest` passes nothing for the newest.
  - A flag decides it, not the kind of tool: nothing in the catalog tells a CLI tool, where an installed version fits, from an editor, where the newest is wanted.
- What the recipes offer below a name is one list, `Offered`: flat index keys one level below it, and a template's version axis. The type of an entry decides nothing there.
- A template's own index key names a family, not a module. `SolveName` never returns one, so a caller that needs a module cannot mistake it for one.
  - `SolveNameOrFamily` returns it, with `IsFamily` true, for a caller that can ask which variant is wanted. `create` is the one.
  - A module always wins: the key is tried only after the module steps, with and without the distro, found nothing.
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
- A recipe is skipped when the client cannot use it: a directory source's file does not read, or a recipe's `#MIN_VERSION:` is above the client.
  - The rest of the source is kept. Each recipe is read on its own, so one file's error says nothing about another.
  - One rule serves both, so a name never changes what it builds without a word.
- A skipped recipe keeps its names claimed. A name only it answers is refused with why, and no later source and no conda fallback answers for it.
  - A plain recipe claims its name. The bare and partial names that reach it are refused too, when no other version answers them.
  - A template claims every name its `#TARGET:` fits, with any value, and the bare family name. `#TARGET:` is read alone, so a template whose other headers are broken still claims.
  - A template whose `#TARGET:` cannot be read claims by its file name without `-template`.
  - An older version that is usable answers a bare or partial name.
  - A folder that does not read claims every name below it, since what it holds is not known.
  - An installed overlay still resolves past it, since it runs without its recipe.
  - A `channel::` name is conda's, whatever the recipes claim.
- A recipe for a newer client is listed with the release it needs. One that does not read is reported instead.
  - Its `deps`, `ph` and `arch` are never decoded, since a newer client may have changed their shape.
  - It claims by its name and `#TARGET:` alone, so a template for a newer client claims its whole family.
- Only an HTTP source has an index or a cache. A directory source reads its files, which are authoritative and free to stat.
- A client reads only `index/recipes.json.gz` and `index/helpers.json.gz`. The index exists for a fetch, so it is compressed once when it is written, whatever the host.
  - A source may keep the plain `.json` beside it, as cnt does, so its git history shows each change. No client reads it.
- An entry stores what a lookup needs without fetching the recipe, and nothing derivable.
  - A recipe is a template when its `#TARGET:` has a token, so `is_template` is not stored. A variant keeps its target as written and is not a template, so the flag stays a field set when an entry is read.
  - `type` is stored only when `#TYPE:` changes what `DeriveType` gives. Otherwise it is derived when the entry is read, by the function the recipe reader uses, so there is one rule.
  - A lookup needs the type without the recipe: `min=` or `max=` on a data dependency is refused from the index.
  - `env` names the variables the `#ENV:` lines export, without their values. A slot that requires variables can then offer an overlay that is not installed.
- `#PH:` lists per architecture:
  - A source hands out its entries as one machine sees them. Every caller that reads a template's lists sees that machine's, and none passes an architecture.
  - A name only another machine's list holds is `ErrUnsupportedArch`, not a miss. A miss would let a later source or the conda fallback build a version the recipe withholds from this machine.
  - The index keeps one entry for each `#PH:` line: under `ph`, each axis is a list of lines, each with its `arch=`, values and `default=`. A range is counted out, so a reader needs no rule for it. One shape serves an axis with and without `arch=`, and a default stays beside its own list.
  - A machine's lists are derived when a source is read, and never stored. The index is built from the recipes, never from one machine's view of them.
- A remote source skips only what needs a newer client, which the entry's `min_version` says. Its index is built ahead, and a recipe is read only when a build fetches it, so a bad one fails that build alone.
- A stale index beats a failed fetch. An expired entry with no route out is served with a flag set. That is a compute node, not an error.
  - A 404 is an answer, not a failed fetch: the file is gone, and an old copy would list what the source no longer offers.
  - A web page, or an index that does not decode, is a failed fetch. A login or proxy page answers 200, and caching one would break the source until it expires.
- A path in an index is refused when it leaves the source, since the source chose it and it names a file in the cache too.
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
