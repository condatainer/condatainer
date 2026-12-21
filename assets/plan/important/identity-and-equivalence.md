# Identity and equivalence: goal and design

## Goal

A recipe says how to build an overlay, and building it twice does not give the same bytes. Conda resolves a newer build of a package, and an upstream server replaces a file.

So every overlay carries two keys, and each answers one question.

| Key | Question | Used for |
|---|---|---|
| **Identity** | Which exact build is this? | Reproducibility: a project lock pins it. |
| **Equivalence** | May this stand in for what was asked? | Reuse: a prebuilt copy, or an overlay that is already installed. |

- Identity is strict. Two overlays with one identity were built from the same inputs.
- Equivalence is a judgment about the recipe. It leaves out what changes between builds and does not change what the overlay does.
- A project accepts an equivalent build by default, and can be set to accept the identical one alone.

## What a key is

A key is a **scheme** and a **digest**, written `scheme@sha256:…`. The scheme says what went into the digest, and two digests under two schemes are two different keys. A scheme's name ends in its version, which this page leaves out.

| Build type | Identity | Equivalence |
|---|---|---|
| script | script identity | script equivalence |
| definition (`os`) | definition identity | definition equivalence |
| Conda | Conda explicit | Conda environment |
| frozen environment | payload tree | the same |

- A build type has one fixed pair, and an overlay records which one it used.
- A Conda key is the stored export as it is. The identity is the exact package URLs, and the equivalence is the packages as requested.
- A frozen environment has no recipe. Its one key is a digest of the files in it.
- Every key is worked out from what the overlay carries, so anyone can check it and nothing is taken on trust.

## What goes into a recipe's keys

| Input | Identity | Equivalence |
|---|---|---|
| the type, and the `#ENV:` values | yes | yes |
| the recipe, comment lines removed | yes | yes |
| `#PH:` choices and `#VAR:` values | yes | yes |
| the architecture | yes | no |
| the bytes of each `#INPUT:` file | yes | no |
| a definition's upstream image digest | yes | no |
| each dependency, by its identity | yes | no |
| a dependency named in the overlay's own name | no | by name and version |
| a data dependency | no | by its equivalence key |

- **The name stays out.** A key says what was built, not what it was called.
- **The URL stays out.** The same file from a mirror is the same input, and a link that carries a token is never published.
- **A re-cut file moves identity and not equivalence.** A recipe asks for the file, and not for one cut of it.
- **A dependency counts toward equivalence only by what it is to this overlay.**
  - A data overlay is part of the result, so its content counts.
  - An app named in the overlay's own name, such as `star` in `grch38/star/2.7.11b/gencode47-151`, counts by name and version.
  - Any other app was only used to build it, and does not count.
- Only a data recipe has dependencies. An app and an OS are self-contained.
- A dependency with no recorded key is marked `unrecorded`, and the overlay says its provenance is incomplete.

## Architecture

An image is `noarch` when every `#INPUT:` line is `noarch` and the script does not run `micromamba`. Any other overlay is for the machine that built it.

- **The recipe decides.** A prebuilt is looked up, and a plan is shown, before anything runs.
- **Nothing is inferred from the files.** Portability is declared, and a script that installs from Conda is never portable.
- **Identity names the architecture.** A project lock pins an overlay by name and identity, so two machines' builds must not share one. One tarball for both machines has one digest, so the inputs alone cannot tell them apart.
- **Equivalence does not.** A published tag already ends in the architecture, and a comparison checks the host first. An overlay for another machine is never a candidate.
- Conda needs nothing, since each package URL names its platform.

## Where the keys are used

- **A project lock** pins an overlay by name and identity.
- **A registry** holds a copy under a tag made from its equivalence key and architecture, so one lookup finds a prebuilt without opening it.
- **A comparison** gives one of four answers: exact, equivalent, different, or unverifiable. Unverifiable means a record is missing or damaged, and is never read as different.
- A comparison checks the architecture, the type and the name before it looks at a key. A match between overlays that fail one of those means nothing.

## Checking a key

- A key is derived again from the recipe and records inside the overlay, and compared with what is recorded. One that does not match is unusable.
- A launch reads only what it needs to mount, so an unusable key never stops a run. It stops a pull, a lock and a restore.
- A locked rebuild derives with the schemes its lock recorded. A newer scheme would otherwise fail every lock for a reason that says nothing about the overlay.

## Definitions

- Only a `docker` or `oras` stage has an upstream. Its reference is resolved for the host's platform, and never to the multi-arch index, which would give two machines one digest for two images.
- A registry that cannot be reached records `unrecorded`, and the build goes on. The gap is visible and is not an error.
- A locked rebuild uses the recorded digests and never resolves again.

## Changing a key

- A new input to a key needs a new scheme, since an older client would ignore it and derive another key. Until the announce, a scheme changes in place.
- Provenance never enters a key: the source collection, the date, the tool versions and the place a file came from.
- A change to a key gives every overlay of that scheme a new identity. Each is rebuilt, and a project lock that pins one is locked again.
- There is no repack. A `data` overlay records its dependencies' identities, so a rebuild goes dependencies first.

## Open

- **New notation.** A key takes the recipe with comment lines removed, and the choices a few headers record. A header added later that changes what is built has to reach a key, and so needs a new scheme. Which new notation changes the build, and which only describes it, is decided header by header.
- **The schema version.** Every format stays at version 1 until the announce, so a scheme changes in place. After the announce a new scheme version has a cost that today it does not.
- **The cost of equivalence.** A digest does not say what went into it. Whether two overlays may substitute is a judgment kept in the scheme's rules, so a change to what equivalence takes gives every overlay a new equivalence key.
  - A registry tag holds 12 digits of the key and no scheme, which is in the copy's annotations. A new scheme finds none of the old copies, and an old client finds none of the new.
  - Every published prebuilt is republished, and the old ones stay behind under tags no one asks for.
  - A project that accepts an equivalent build then misses what was published before.
  - Identity can take a new input the same way, but it is a key one pins and does not look up.
- So what equivalence takes is settled before the announce. After it, the version is hard to bump.
