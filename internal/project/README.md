# internal/project

`cnt-lock/` is the tracked record of which exact artifact satisfies each dependency a project declares.

## What the lock holds

- Pins, plus the vendored manifests and rebuild sources. Everything git should carry.
- Nothing machine-local: no payload, no absolute path, no hostname, no restore result.
- A checkout is a complete rebuild specification on a machine that has never run CondaTainer.
- Nothing derivable is serialized.
- Requests come from rescanning the scripts. Identity, type, platform, sources and edges come from the vendored manifests. The closure comes from following edges.
- A stale copy therefore cannot disagree with the truth.
- Output is deterministic, so a lock shows up in a diff only when it changed.
- Unknown fields are rejected. A lock from a newer build may mean something this one would drop on the next write.
- One entry directory is one artifact's records: `manifest.json` plus the sources it names.
- It is the same directory an image carries at `/.cnt/provenance/`, read by the same code. Two readers could drift into a lock that verifies against an image that does not.
- `.helper-history/` and `.lock/` are the gitignored exceptions.
- `.helper-history/` is machine-local recency, and a checkout restamps mtimes.

## Reading older and newer locks

- A newer build reads an older lock by translating it in memory. It writes the newest format only when `project lock` runs.
- An older build refuses a newer lock and says to update. The version is read before any other field.
- Unknown fields are refused. An older build that rewrote the lock would drop what it did not understand, or leave a new field pointing at a pin it removed.
- `lock/testdata/lock_v1.json` is a version 1 lock. Every later build keeps reading it to the same pins, so it is never edited to fit a change.
- `Verify` recomputes every key from the vendored sources. Every identity scheme a release has used stays in the code.
- A run of pins reads each vendored entry once. Each pin extends the previous verification with the entries it wrote, then checks the pins and edges in memory.
  - The verification is passed from one pin to the next, never kept in a variable of the package. A write can then not be answered from a state before it.
  - An entry that pruning removes is dropped from the carried verification, so a later pin that writes it again reads it.
- A command verifies once and hands the result to what it reports from. `project lock` returns it in its result, and `project status` passes it to its two checks.
  - `Standing` keeps no verification. The dashboard server and the helper UI hold one across lock edits, and a kept result would answer from before an edit.
- The selected distro is read from the base pin's own entry, not from a verification of the lock. It is asked for on every `list`, `search` and `run` line of work, so its cost must not grow with the lock.

## Changing the lock

- A command that changes `lock.json` or `ignore` holds a file lock from before it reads the file until it has written it.
  - Two commands that each read first would publish over one another's pins, and pruning would delete an entry the other had written and not yet pinned.
- A second command waits. Scripts pin several overlays in parallel, and a refusal would make each one retry.
- `registry push` holds it for one recorded location at a time. An upload can take hours.
- `set-distro` asks before it holds the lock, so an unanswered question stops nobody.
- The file is in `cnt-lock/.lock/`, which git ignores, and is never deleted. A writer waiting on a deleted file would hold a lock nobody else sees.
- `cnt-lock/` is opened again once the lock is held. NFS keeps a folder's contents cached, so a `lock.json` another machine has just created would look absent.
- Reading takes no lock, so a run works from a read-only checkout.

## Architectures

- A pin holds one artifact per architecture: `amd64`, `arm64`, or the one `noarch`.
- An artifact's identity includes its build history, and history differs per architecture. So each architecture has its own identity and its own entry.
- `noarch` describes the overlay itself, not its history. A `noarch` overlay is portable, but one built over an architecture-bound tool still has one identity per architecture.
- Nothing infers `noarch`. A recipe declares it.
- `archs` is declared, not derived. A lock of `noarch` pins gives nothing to derive it from.
- `project lock` writes the host's artifacts and keeps the others.
- Restore and `exec` read only the host's artifact, then `noarch`. They never rebuild from another architecture's recipe.
- A `noarch` pin whose rebuild needs another architecture's tool is fetched from the registry. `--no-prebuilt` is refused for it.
- Validate expects every covered architecture for every pin, except where the recipe's `#INPUT:` lines leave it out.

## Remotes

- A remote is a repository coordinate plus the manifest digest of the artifact's architecture. Never a mutable tag.
- Remotes are keyed by artifact, at the top of `lock.json`. Only a pinned artifact has one.
- A remote never lives inside an entry directory. An entry's bytes are the key preimage, and a registry location is mutable information. It must change without the artifact changing.
- Remotes are written by machines, never typed.
- One is recorded only when something confirmed the artifact is there: a collection's registry holds the build tag of this exact identity, or `project registry push` just put it there.
- A digest nobody verified is a lock entry that fails on someone else's machine.
- A remote cannot live in the artifact. It is a digest over the pushed content, so embedding it would need the digest before the bytes exist.
- Order is retry priority. A pin records its upstream remote before any push, so the free location is tried first.

## Which files are scripts

- A script is any regular file whose first line is an interpreter line `run` accepts. The name does not matter.
  - A Python or R analysis script declares like a bash one.
  - A file with no such line is never opened past its first line.
- The scanner runs no `git`. A directory owned by another user, a missing `git` and a project outside a repository behave the same.
- It reads the `.gitignore` of every directory it walks, relative to that directory. It does not read `.git/info/exclude` or the user's global ignore file.
- An ignored directory is skipped whole, so `venv/`, `renv/` and `node_modules/` are never opened.
- A `.gitignore` that cannot be read stops a command that writes, checks or publishes the lock. Without its rules the scan would pin what the project leaves out.
  - `run`, `project status` and `project list` warn and go on without its rules, since they change nothing.
- A file git tracks but `.gitignore` matches is ignored too. The scanner never asks git which files are tracked.
- Every dot-directory and `cnt-lock/` are skipped.
- `cnt-lock/ignore` is the lock ignore list. It leaves a script in git and out of the lock.
  - It is committed with the lock, so the team scans the same files.
  - It is applied after the `.gitignore` files and has no `!` line.
  - A file `.gitignore` ignores is not part of the project. A lock that recorded it would make no sense, so bringing it back is an edit of `.gitignore`.
- `run`, `create --needed-by` and `project lock` decide membership with the same rules (`IsMember`). A run and a lock cannot disagree about which scripts a project owns.
- A file that cannot be read may be a script, so `project lock` refuses. Skipping it would drop the pins only that script declares.
  - `project status` and `project validate` report it and call no pin stale, since it may declare any of them.
- `project ignore` stores each line anchored at the root, so a line means the same from any directory.
  - It skips a path `.gitignore` already covers, since that file is already out of the project.
  - A typed path is read from the current directory, because it is naturally typed there.
  - It rewrites the file sorted, so the diff is the lines that changed.
- `project ignore --list` covers the `.gitignore` files too. The question is whether a script is locked, whichever file decides.
  - It has a row for each rule, with a count, so its length does not grow with the project.
  - An ignored folder is counted once and is not read. A `node_modules/` costs nothing.
  - A dot-directory and a symlink are left out by a fixed rule, not by a file, so they are not shown. A symlink that a line names is. `project status` reports the other symlinked scripts.
- `project status <path>` answers which scripts are locked. Plain `project status` prints no scripts, since a large project has many.
  - A row is a folder directly under the path, so the length does not grow with the number of scripts. `--scripts` lists each one.
  - An ignored script is not counted. Leaving it out was a choice, and counting it would make every such row look wrong.
- A script that is not a member is read as a script outside the project: its `#DEP:` are resolved, and nothing is pinned.
- A `#SLOT:` pins its default and every `choices=` entry, open list or not. Listing an overlay says the project uses it, so a restored project must have it. An overlay the author does not list is not recorded.
  - A request only a slot names is `SlotOnly`. A run mounts a slot's overlay only when the slot binds it.
  - A slot with no default and no choices pins nothing.
  - What a slot lists is `slot.Decl.Listed()`. `create --needed-by` installs the same set.
  - A slot follows the rules of a `#DEP:` in a project. An overlay with no pin of its own, such as one a slot with an open list is bound to, resolves as an unpinned name does, is not recorded, and is marked.

### Reading `.gitignore`

- The `.gitignore` reader reads the `.gitignore` pattern syntax with no library and no `git`, so the answer is the same for a directory owned by another user and a project outside a repository.
- A matcher answers for one path, relative to the directory its file lives in. Layering several files is the caller's.
- It does not test a path's parents. A walker skips an ignored directory, so git's rule that an ignored directory cannot be re-included holds.
- `**` is special only as a whole component. Beside other text it reads as `*`.
- A line that cannot compile is skipped, as git skips it.

## Manual pins

- `Pins` is a projection of the scan. Reconcile deletes every key the scan does not produce, so the map can be rebuilt from nothing.
- A manual pin opts out of that sweep and nothing else.
- Some artifacts are named by no `#DEP:`:
  - A helper's `#DEP:`. A helper lives in the data directories, not the project, so the scanner never reads it, and a helper never pins. Those overlays are the user's to pin later, if they want reproducibility.
  - A helper kept in a project as a `.sh` file is read like any script. Its `{placeholder}` names are reported and never pinned.
  - Its `optional=true` line is a finding, as an unknown option.
  - A frozen environment. It is what analysis runs in, not something a script consumes.
- The manual flag is derived once, at pin time, then recorded. Deriving it on every run would turn the sweep into a no-op.
- A scan that cannot run answers "declared". The pin stays sweepable, so a later `project lock` can still correct it.
- Re-pinning never clears the flag. What changed is which artifact answers, not why the pin is there.
- `project unpin` is the only way out of a manual pin. A pin a script declares is refused there, since the next Reconcile would pin it again.
- No scan shows a manual pin, so `project list` reads the lock and marks them.
  - It also scans the scripts, only to mark a pin that a `#SLOT:` alone names. The lock does not record why a pin exists, because a build rejects a lock field it does not know.
  - A failed scan marks nothing, and the listing still works.
- Overlays a helper used but the project does not pin are reported apart from `#DEP:` findings. They are never written as pins.
  - `project status` prints only their number, since some stay unpinned on purpose. `--helpers` lists them all.
  - `project lock` does not mention them. It answers for the scripts.
  - A name is listed only when it is pinned, or an overlay of exactly that name is installed. A short name says the version has no effect on the analysis.
- A manual pin no helper is recorded using is not reported. A helper that has not run since recording began looks the same as one that no longer needs the pin.

## The project's root

- `base:` is a reserved pin key. It holds the artifact restore treats as the container root.
- Without it, a project would mean whichever `default_distro` the restoring machine has.
- It is an ordinary pin at a fixed key. No manifest type says "this is a root", because `os` covers both.
- `project init` and `project lock` write it when there is none, from the configured default distro. There is no closure to walk to decide, and recording one costs nothing.
- An existing base is never replaced by `project lock`. One machine's `default_distro` must not change another's choice.
- `project set-distro` changes it, and `--default` goes back to the configured default distro.
- `project set-distro` takes `distro`, `distro@identity` or `distro identity`. Two builds of one base can be installed, and the first found is not a choice the user made.
  - Without an identity it takes the first found and lists the others.
- `project set-distro` asks before the base moves to another distro, and `--yes` answers it.
  - Environments are built per distro. Another glibc or system library can stop them from working.
  - It only warns about them. Finding every environment would mean scanning the project.
- `project set-distro` refuses while another pin names the old distro. Such an overlay is run as the root itself or mounted on it, so the project would mix two distros.
  - The way out is to change the scripts and `lock`, or `unpin`. The new names then hold no pin of the old distro.
  - It changes the base alone. Pins, environments and scripts stay as written.
- Reconcile never sweeps it, and the scan never produces it.
- Restore runs it first. Nothing in the manifest graph points at it, since `os` carries no `#DEP:`, and every rebuild needs its path.
- `--only` cannot drop it. A job rebuilding one artifact must resolve its root from the lock, not from the compute node's configuration.
- A `.def` rebuild ignores it. It bootstraps its own root.
- Inside a project, `exec`, `e` and `run` resolve the root from the lock. An unresolved root refuses, naming `project restore`. It never falls back to the machine's `default_distro`.
- Bare names (`search`, `list`, `remove`, `inspect`, `show`, completion, `create`) use the project's distro too, so `build-essential` means one artifact whoever types it.
- The distro is read from the base pin's manifest name, so a fresh clone answers before restoring anything.
- Those lookups fall back to the configured distro instead of refusing. They serve display and completion.

## The environment under a writable image

- A pinned `env.sqf` is held to its pin under a writable `.img` too. The `.img` may change, and what is under it stays as locked.
- The callers that mount for an analysis hold it, since the container setup cannot import this package.
- The `overlay` commands that maintain an environment do not, since changing it is their job.
- `e` only warns about the environment it loads by itself, since it is for interactive work.
- A snapshot with no recorded remote is never offered to `restore`. Only a registry can supply one, and restore reads registries from the lock alone.

## Where a project publishes

- The destination and its `audience` are tracked. Every collaborator pushes to the same package.
- The coordinate grammar is duplicated here, not imported from `registry`. That keeps `Verify` checkout-local: no network, no credentials, no registry.
- The source repository is derived once from the git origin and recorded. Two collaborators with different remote spellings would otherwise publish different source annotations.

## Publishing

- A pin no script declares is a problem of `project validate`, and so of push and gc. The base pin and a manual pin are exempt. `project lock` drops it.
- Push gates on the lock checks of `project validate`, not on `Verify` alone. Verify cannot see a declaration nothing can pin, so a lock can be valid and still unrestorable elsewhere.
- A dry run reports those problems and still plans.
- Push never builds. An artifact missing at its locked identity is a refusal naming the restore.
- Publishing something the checkout did not describe would put bytes in a registry that no lock vouches for.
- Planning has two halves. `Build` works from the checkout alone. `Refine` asks the network whether a collection or the destination already has each artifact.
- Refine only removes work, so an unreachable registry leaves the plan as computed.
- An overlay its source's registry serves is not uploaded, so the project's audience does not refuse it. `--all` asks for the upload, so there it does.
- A public project may rest on a restricted source's copy. That warns and is not uploaded, since a push must not copy a restricted source's overlay to a public registry unasked.
- A frozen environment inverts the usual fallback.
- Every other artifact can be rebuilt from its vendored recipe, so a registry is an optimisation. A snapshot vendors nothing, so a registry copy is the only source.
- It is refused at plan time as unavailable, not planned as a build that must fail.
- `--no-prebuilt` is ignored for it. Building is impossible, so no preference is left to express.
- Recording is one lock transaction per artifact. An interrupted push keeps everything that landed, and a rerun skips it.
- A rerun adds the name tag of a build already there when the name has none. It never moves a name tag from another build, since only an upload changes what a name gives.

## Collecting a project's registry

- `project registry gc` keeps what the lock pins and removes the rest. An empty pin set is refused, since it would remove the whole repository.
- Older commits pin other digests. Reading them is `--git-history`, which is opt-in because it sees only `HEAD`'s ancestry.
- A shallow clone is refused with `--git-history`. Its history stops short, and the run would remove what an older commit pins.
- A snapshot cannot be rebuilt, so removing one is final for any commit that pins it.
- A registry that a source declares is refused. It belongs to `registry gc`.

## Scanning

- A declaration counts wherever it is written. The scanner and `run` share one tokenizer, so they cannot disagree about a script.
- Symlinked directories and scripts are never followed. A lock describes the checkout.
- A symlink the scan skipped is reported. A script link is a warning, since its `#DEP:` is never pinned. A directory link is a note.
- `run` applies the same rule. A script that is a link, or is below one in the project, is outside the project.
  - Git records the link and not the target, so the lock cannot promise what the target needs.
  - Relative files are looked for beside the link, so a run through one could mix two places.
- The project folder itself may be reached through a link. One folder often has two paths on a cluster, and its scripts are the files the scan read.
- `cnt-lock/` and every dot-directory are skipped. They hold tool state (`.venv`, `.snakemake`) whose scripts are not this project's.
- A build recipe is skipped. Its `#DEP:` are build dependencies already recorded in that artifact's provenance.
- A recipe is identified by `$CNT_BUILD_PREFIX`. That is a property of the file itself.
  - `run` and `create --needed-by` refuse a recipe by the same rule (`lock.IsBuildRecipe`). A recipe run as a script has no `$CNT_BUILD_PREFIX`, and in a project its `#DEP:` would be dropped.
- A folder convention or a sibling `.sqf` would make a script's meaning depend on something outside it.
- An analysis script is locked when every line has its own pin under its own full name. A result should say which version produced it.
  - An analysis has no update step, so the version a script ran with stays written in it.
- A short line is a partial version, no version, a range, or a name that needs the distro.
  - `lock` creates no pin for it, and `status` and `validate` report it even when another line's pin fits.
  - `run` still resolves it, for convenience: the newest pin that fits, else what is installed. It can move, so it is always marked.
- `lock` fills in no distro. What is recorded leaves nothing to guess.
- A declaration is one of four kinds:
  - A name pins. It resolves by identity.
  - A project-relative `.sqf` pins. Restore owns that path.
  - A writable `.img` does not pin. It has no identity.
  - An external `.sqf` does not pin. Restore does not own that path.
- Both unpinnable kinds fail for one reason: a pin records where an artifact will be, and neither has such a place.
- An unpinnable declaration is always a finding. `project validate` fails, and `project lock` warns and still publishes the rest.
- Nothing silences one. A marker would make the hole a formality, and the hidden artifact is usually the environment itself.
- The remedy differs by kind. Freeze a writable `.img`. Copy an external `.sqf` under the project.
- One finding is reported per dependency, decided after every script is read.

## Names to mounts

- This package is the one entry from names to mounts, inside a project and out: `exec`, `run`, slots, the helper and the dashboard. With a lock a name answers to its pin, then live. Without one, live.
- Live means what is installed, completed by `module.Complete`. It reads no recipe and builds nothing.
- A pinned build is looked up in `cnt-lock/images/` first, then in the configured roots. A live name never looks there.
- The folder is added by resolution, not to the image search paths, so `list`, `remove` and `store` leave it out.
- The project holds builds in `store/` only. A plain file there takes no name.
- A plain `restore` sends a build whose name is taken to the project, never to a shared `store/`, where nobody can tell which project uses it.
  - A project that cannot be written keeps none, so the build goes to the layer's `store/`. A checkout someone else owns still restores.
- `cnt-lock/images/.gitignore` holds `*` and is not tracked, so a `git reset` keeps the builds.
- `project store add` copies what the pins resolve to here, an equivalent build too, since that is what runs use.
- It leaves out path pins, already in the project, and build dependencies no pin names.
- `project store gc` goes by the lock, not by age. It keeps what a pin names or resolves to, and refuses a lock that pins nothing.
- The distro a bare name expands under is one answer: the standing project's root, else the configured default.

## Where a relative path points

- A script's relative file is looked for beside the script, then in one other folder. A file typed with `-o` or `--slot` is read from the working directory.
  - A run's other folder is the working directory, so a path means the same inside and outside a project.
  - `lock`'s other folder is the project root, since it cannot know where a run starts.
- The script comes first because `lock` and `run` both know where it is.
- A script's value is a `#DEP:`, or what its `#SLOT:` lists. A `--slot` value the script does not list is typed.
- Each script gets its own request for a relative path, so `step1/run.sh` and `step2/run.sh` both writing `x.sqf` pin two files.
- The stored key is always root-relative, whichever folder answered.
- A pin only verifies the file a run finds. A file with no pin mounts, marked, as a name with no pin does.
  - A file that differs from its pin is refused by a run. `lock` and `status` warn and keep the pin, since only `project pin` moves it.
  - A writable `.img` is never marked or counted. It has nothing to pin, and `lock` is where that is said.
  - A file found in neither folder is looked up under both keys, so a fresh clone is told what to restore.
- Mounts are resolved to absolute paths, so where a job runs does not matter to them.
- A job runs where it was submitted from. A script that names another working directory is refused.
- A project can hold steps in subdirectories, each run from its own.
- Reconcile and Resolve check pin membership only, so a fresh checkout resolves before anything is restored.
- A run mounts, for a name with no pin of its own, an existing pin whose version it admits, newest first. Two scripts naming one dependency at different precision then agree. `lock` and `status` do not count it.

## Where a restored artifact lands

- What asked for an artifact decides where it goes. Depth in the graph decides nothing.
- A named pin is addressed by identity. Any readable images root satisfies it, and a new copy lands where the store's rule puts it.
- `--layer` chooses where new copies land, never which copies count. A copy in another layer is the same build, and a second one would only take space.
- A `path:` pin is a project output. It must exist at exactly the declared path.
- A copy in an images root is not a substitute. Adopting one would report success while the path stays empty and the script fails at mount time.
- A build dependency is a closure node no pin names. It is not installed.
- It is built in a restore-scoped directory and removed afterward, even on failure or cancellation.
- A dependency is needed to rebuild an artifact, never to use it. One already installed is adopted in place.
- `--keep-build-deps` installs new ones by the named rule instead.
- When a pin and a dependency share a name at different identities, the pin keeps the bare name. The flat name answers `exec -o`, `list` and other checkouts, so it belongs to what someone asked for.
- The restore directory is under the stable writable tmp root, not `CNT_TMPDIR`. Several conda environments exceed node-local scratch, and a job sweep must not remove it mid-restore.
- A destination that already holds something not matching the lock is recorded as a replacement in the plan.
- A write-protected file is skipped in the plan too. One in use is refused only when it is replaced, since it can be free by then.
- A symlink to the pinned build is adopted. Its identity is read from the overlay, so where the file is kept does not matter.
- Any other symlink, or a folder, is skipped even with `--replace`. Replacing what a link points at would write outside the checkout, and a rebuild can take hours before it would be refused.
- Replacing is right, since a restore exists to make the checkout match the lock. Replacing silently is not.
- Two paths pinning one artifact are two steps.
- What builds over an artifact pinned only by path uses the file at that path. It is the locked build, so no second one is made.
- An artifact pinned by name and by path is acquired once, by name, and copied to the path. Both files are the same build, and two rebuilds could differ.
  - It is a copy, not a link. A project path must outlast a store cleanup.
  - A different file at the path holds back only the copy. What builds over the artifact uses the named one.
  - A submitted build makes the copy in its own job, so one restore is enough.

## Restoring chosen overlays

- `project restore` takes pin keys as arguments. Each restores that pin, what it needs, and the base, which is always kept.
  - An argument is read as `project pin` reads one, so `overlays/tool.sqf` on the command line means what it means in a script. A `path:` key is taken as written.
  - A key matches exactly as the lock holds it. A partial name never picks a pin, since a wrong guess restores something else.
  - A build dependency has no pin key, so it cannot be named. A dependency a run needs is declared by the run script, and then it is a pin.
- `project restore --input NAME=VALUE` is the flag of `create`, with the same checks and the same refusals.
  - An overlay that declares the input is rebuilt from the source named, never downloaded from a registry, as a `create` build is. An installed one is left, with a warning.
  - A name no overlay of the narrowed plan declares is refused with the declared names. A name two overlays declare is refused with both, and the person restores one of them.
  - A rebuild is checked against the lock by its match mode, and an input's digest is part of the identity only.
    - A mirror gives the same bytes, so the same identity, under either mode.
    - A different file is accepted as equivalent and reported under `equivalence`, the default, and refused as not identical under `identity`.
  - A source answers an asked input too, so a rebuild that would ask needs no terminal.
  - The source is recorded nowhere. A submitted rebuild reads it on standard input, before its answers, never on the command line. A job gets only the inputs its own rebuild, and the build dependencies it produces itself, declare.
- Programs that run `project restore` keep their own forms.
  - The helper's launch passes its keys after `--`, so no key is read as a flag.
  - `--only` stays hidden. It names an artifact by its lock key, which a dependency has and a person never writes, and a submitted job must build exactly what it was sent for.
  - A submitted job takes no overlays. The selection decided which steps there are, and each job is one artifact.

## What a restore skips

- A problem of one overlay skips that overlay, so one lost snapshot does not hold back the rest.
- What is rebuilt over a skipped overlay is skipped with it. Every rebuild but a definition build runs over the project's root.
- A rebuild never falls back to the machine's `default_distro` when the root is not available.
- A skipped overlay makes the restore fail, so a script does not take a partial restore for a whole one.
- An invalid lock and a dependency cycle stop everything, since no part of the plan can be trusted.
- Restore asks no permission to go on. It produces only what the lock names, and overwriting a file needs `--replace`.

## Questions a rebuild asks

- Every question is put before anything is acquired, so no one has to wait through a long rebuild to answer the next.
- The plan is shown before the first question, so an answer is given knowing what it is for.
- Answers are typed or piped, never flags. A link on a command line lands in shell history and `ps`.
- Answers are never recorded in the lock.
- A submitted job reads its answers on standard input, in the order of its plan.
- A job gets only the answers for what it builds: its own overlay and the build dependencies inside it.
- A rebuild another producer holds asks nothing, since the answer could not be used. This is looked for before the first question.
- Planning claims nothing, so a dry run does not look.

## What may satisfy a build dependency

A pin answers for its own keys. A build dependency only has to leave its dependent's equivalence key unchanged.

| Edge role | In the dependent's equivalence preimage | May be satisfied by |
|---|---|---|
| `data` | the dependency's equivalence key | anything carrying that equivalence |
| `app` | the dependency's `name/version` | that version, any build of it |
| `history` | nothing | any version of that name |

- The exact recorded identity is preferred in every case. It yields the exact identity for the dependent too.
- Where two dependents disagree, the stricter role wins.
- Under an `identity` project only the exact identity is accepted. A substitution would produce a dependent the mode rejects anyway.
- The recipe's `#DEP:` range is never consulted. It governed which version was first built against, and the manifest edge records that outcome.
- Restore reproduces recorded outcomes. It does not re-run authoring decisions.

## Scheduler submission

- A rebuild whose recipe carries scheduler directives is submitted. The job re-enters as `project restore --only <artifact>`.
- Nothing about the build is serialized into the job. The lock is the specification.
- The split is decided before the first step runs, because a dependency comes before its dependent.
- A build dependency is never its own job. Its directory cannot cross a job boundary, so the dependent's job produces it inline.
- `--keep-build-deps` makes it an ordinary step with its own directives. That helps when a dependency needs more of a machine than its dependent.
- A step is submitted when its recipe, or an inline build dependency, declares directives. Otherwise a heavy dependency would drag its light dependent onto the login node.
- A step whose dependency or root was submitted is submitted too, with an `afterok` edge.
- Jobs are submitted before the next step that does work in the foreground, so none waits for a local build that can take hours.
- A refused job blocks only what waits for it. The other jobs are still submitted.
- Each declared project path is one job.
- The submitting process reserves the target with an ordinary producer lock carrying the job ID. There is no job-state file.
- Re-running the restore is the resume. It reports live jobs, clears dead ones and resubmits, and adopts published output.
- A submitted restore job runs in the project root, or the submission is refused.

## The match mode is the project's

- Whether a substitute artifact is acceptable is a fact about the project. It is the lock's `match` field, and absent means `equivalence`.
- `Resolve` and restore both default from it, so `run`, `exec`, the dashboard and restore hold one project to one rule.
- An explicit mode still wins. `project registry push` passes identity, since it publishes exact artifacts.

## Acting in a project

- `run`, `exec`, `create --needed-by` and a helper's required overlays act in the project the caller stands in. Standing elsewhere is the opt-out.
- `Standing` is the one implementation. Every caller finds the root, loads the lock and refuses the same way.
- Only `project init` creates a project, so a command typed in a subfolder never makes a second one.
- Every command but `project init` acts on the nearest project at or above, and a `project` command says which.
- A file typed to `project pin` or `unpin` is read from the working directory. A `path:` key is from the root, so a printed command that uses one works anywhere.
- `--project DIR` relocates the whole invocation. `--no-project` disables lookup. They are mutually exclusive.
- A request classifies through `ParseDeclaration`, the grammar of `#DEP:`. A project path answers to the lock.
- A declaration may carry `min=` and `max=`. A pin names one release, so a ranged declaration is answered by a pin of a release in range, and `project pin` on one is refused like a partial name, listing the installed releases in range.
  - With no pin in range, `run` resolves the installed release the declaration means and says it is not pinned, as for a partial name.
  - A version written in full that is installed and in range is that release, so `samtools/1.22 min=1.10` is `1.22`. Otherwise it is the newest installed release in range.
  - A pin key never carries a range. Verification refuses one a hand-edited lock carries.
- A declaration may carry `type=`. It is not part of a pin, so lines that differ only in `type=` share one pin key and resolve apart.
  - A pin whose vendored manifest records another type does not answer the line. A run goes on to the next pin the name reaches, then to what is installed.
  - `lock` needs the full name, as for any line. It adds no distro and changes no script, so `r/4.4.3 type=os` does not pin `ubuntu24/r/4.4.3`.
  - `lock` does not pin an overlay of another type. Two lines asking one pin for two types are a finding.
  - A pin key never carries `type=`.
- `Standing` sits above `ResolveOverlayPaths`. Other callers there resolve a build's own `#DEP:` or a base image, and none may pick up the lock of the directory the user stands in.
- Resolve never acquires. An absent artifact is an error naming `project restore`.
- A `name:` request is held to an exact identity when it is pinned, not when it runs.
- With no pin, `exec -o` and `run` resolve as they would outside a project: an installed version first, then the catalog's candidates, never a build.
  - A bare or partial name that a pin satisfies mounts the pin, even when a newer or older installed version also satisfies it.
  - A full version no pin covers mounts the installed overlay and is marked `not pinned`. One nothing installed has is refused, and says to pin it.
  - A short name, with at most one slash, that no pin matches as written is read again under the project's distro, so `r/4.6` finds the pin `ubuntu24/r/4.6.1`.
  - A pin's key must equal its overlay's name, so `project lock` and `project pin` need the distro-qualified name. `project pin r/4.6.1` says it is not installed.
  - A helper resolves a name the same way. A name no pin and nothing installed answers is built, as outside a project.
- A live-resolved or equivalent mount is marked. `run`, `exec` and `e` list what they resolved as `request → name@identity`. Outside a project they show only a request that became a different name. A `run` that is about to submit a job and a `--dry-run` leave the list out, since the job's log and the dry-run summary carry it.
- The project's root is the exception. It is fixed, never live.

## Verification

- `Verify` is checkout-local: no installed overlay, store, catalog, configuration, network or payload.
- A fresh clone is either a complete, consistent rebuild specification or it is not.
- Entries are regenerated, not trusted. The recorded keys are recomputed from the vendored sources.
- A vendored recipe this client cannot read does not fail a lock. Only a rebuild opens it, and the plan lists that rebuild as skipped.
- The directory name is addressing, never identity. Renaming a directory cannot make a different artifact answer to it.
- Each dependency edge is followed by name and complete identity, to a child that agrees on both.
- Reachability is the closure, not the pin set.
- Problems are collected, not raised at the first, because someone fixing a lock wants the whole list.
- A lock is untrusted input. Reads are bounded and refuse symlinks, and every path in it must be relative, clean, slash-separated and non-escaping.

## Publication

- Publish marshals, writes a sibling, renames, then prunes. A failure before the rename leaves the old lock authoritative.
- Remotes are reconciled before marshalling, so the written bytes never name an artifact the closure no longer reaches.
- A re-pin at a new identity leaves the old directory until Publish prunes it.
- An artifact directory is staged as a dotted sibling and renamed in. An existing entry that verifies is never rewritten, since one name and identity has one set of records.
- Dotted names are invisible to the listing, so a write in progress is not a validation problem.
- Prune leaves unreadable entries alone. Deleting on a read error would turn a corrupt file into data loss.
- Prune removes nothing while a pin's records are missing or damaged. What they led to cannot be told from an orphan.
- `project lock` never moves a pin because its records are broken. The pin still names one build, and another build of the name is a choice only `project pin` makes.
  - It writes the records again when that build is installed here, and otherwise fails and keeps the pin.
  - A broken pin does not refuse the others. One damaged file would stop the whole project from being locked.
