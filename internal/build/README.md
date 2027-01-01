# internal/build

Builds overlay images from Conda packages, recipes or Apptainer definitions.

## Two axes

- `BuildType` is how a target is built: Conda, Def or Script.
- `artifact.Type` is what the payload is. The two are independent, so a script build can be any type.
- An `app` or `data` build writes to `$CNT_BUILD_PREFIX`, `/cnt/<name>`. The prefix is recorded in the image, so anything baked into the payload stays valid at run time.
- An `os` build has no prefix. Its payload is the root filesystem.

## Activate scripts

- `CNT_BUILD_ACTIVATE_SCRIPT` is the one place a recipe writes its activate script, for `app` and `os`.
- An `os` script is `.singularity.d/env/91-cnt-<name>.sh`, which Apptainer loads itself.
  - Stacked images merge that folder, and Apptainer's own file names are the same in every image. The name makes each image's file its own.
- An `app` script ends in the payload's `etc/conda/activate.d`, which a launch already sources.
  - The recipe appends to a file in scratch, which the build moves in afterwards. `micromamba` and `git clone` refuse a prefix that holds a file.
- `data` gets none, since nothing would load it.

## Dependencies

- `#DEP:` is a build dependency and nothing else. It names what is mounted while the recipe runs, and there is no runtime dependency tree.
- Only `data` may declare one. An `app` is self-contained, and an `os` is by definition.
- A ranged `#DEP:` of a run script or a helper is not a recipe's. It writes bare names, so the recipes answer it through `catalog.SolveDep` with the distro, and conda only when no recipe has either name.
- One with `type=` is named in full the same way before `create` runs. Given the name as written, `create` would call an installed overlay of another type installed.
  - Only a recipe of that type answers, by the type in the index. Conda answers `type=app` alone, and not for a name a recipe offers as another type, which `create` would build.
- The plan resolves each `#DEP:` to one release, in order: the newest installed in range, the version as written when a source has it, the newest a source offers in range, then for a tool the release `conda.Release` finds in conda's channels, which completes a version as `module.Complete` does for installed overlays.
  - Installed comes first, so a `#DEP:` does not rebuild when upstream moves.
  - A version admits its family, and `min=` and `max=` bound it: `samtools/1 min=1.10 max=1.25` admits 1.10 through 1.25.x. A bound outside the family is refused when the recipe is read.
  - The overlay is named after the release found. A family or a bare name is never handed to conda as written, which would build an overlay named by a partial version.
  - Nothing listed is refused when the plan is made, as `#DEP: <as written>: no matching version`, since there is no release to name the overlay after. A package no channel has is `no source or conda channel has it`.
  - `create NAME` and a ranged `#DEP:` of a run script or helper reach conda through the same function, so they agree.
  - The listing is made on the host that plans, so a job asks nothing. A build mounts the newest installed release in range, which is the one the plan built or chose.
  - A root was resolved from what a person typed, so it is not listed again.
  - A moving version is fine here: a data recipe's `#DEP:` is build history and never enters the equivalence key, and each artifact records the release it mounted.
  - `min=` or `max=` on a data dependency is refused when the plan resolves it. A data name's last part is a label, and the text cannot tell `grch38/genome/gencode` from `ubuntu24/r/4.6.1`.
- The dependency edge in the keys is read from the image that is mounted, so it never records a tool that did not run.
  - The keys and the capsule are taken before the recipe runs, since another process may replace a dependency during a long build.
  - A dependency that cannot be read stops the build. One with no manifest is recorded as unrecorded.
- A build's `#DEP:` is a `name/version`, never a path. A running script's may be either.
  - A running script mounts what it names and records nothing.
  - A build's declaration becomes an edge in an artifact that must mean the same thing on another machine, and a path is neither resolvable there nor a key anything can regenerate.
- `recipe.CheckDeps` holds both rules. A catalog recipe's build, `FromExternalSource` and `source lint` call it, never `run` or `create --needed-by`.
- Reading a recipe does not apply them. The type a recipe reads as depends on its source path, and a recipe embedded in an artifact is read without one.
- A `.sif` is a root-only, literal-path reference. It never stacks and carries no build identity.

## `#TARGET:` names the artifact

- An external script or definition is read by the recipe reader, so it answers to a recipe's rules. There is one reader, and a header means the same in both.
- An external build refuses a template. It is built once, to the path `-p` names, so no `#PH:` value is chosen.
- Without a `#PH:`, `#TARGET:` is not a template. It is how an external build gets a name.
- Without a name, `key.Role` never matches a dependency and silently downgrades every `#DEP:` to build history. So an external script that declares a dependency must have one.
- The name and the file path are separate. `#TARGET:` fixes `/cnt/<name>` and the role. `-p` fixes where the `.sqf` lands.
- `create --name` wins over `#TARGET:`, with or without `-p`.
- A path-addressed artifact's filename carries no naming claim. A flat or store scan still requires the filename to encode the name, since there it is the address.

## An app archive

- `create --from` with an archive writes a recipe and builds it as an external script, so the image embeds a recipe like any other.
- The file is downloaded before the build, since the recipe depends on what is in it. The build takes that file through an input override, so what was inspected is what is built.
- It never goes to a job. A job re-runs `create` from a name or a file that stays, and this recipe is neither.
- A dry run does not download, so it cannot say whether the layout is recognized.

## Locked rebuilds

- A locked rebuild builds one artifact from a project lock's vendored records instead of the catalog.
- It is defined by what it refuses: no catalog lookup, no fuzzy version choice, no prebuilt pull by name, no flat install.
- Dependencies are absolute paths, one per manifest edge.
- A template runs expanded and embeds the template. The placeholders come from the manifest.
- A definition keeps its recorded upstream digests, and a Conda rebuild replays `explicit.txt`. Re-resolving would follow a moved tag or a fresh solve.
- The caller supplies the root from the lock's base pin. A `.def` rebuild bootstraps its own.
- Nothing checks the result. The rebuild derives its own keys, and the caller compares them with the lock.

## The build lock

- Each target has a producer lock at the image path plus `.lock`, in `internal/image/producer`, so a build and a registry pull serialize on one path.
- It coordinates creation. The inode lock coordinates readers at replacement.
- A stale lock is cleared only when its owner is gone, under an exclusive lock.
  - A scheduler job is asked of the scheduler, and one that cannot be asked is an error, not a guess.
  - It is asked with submission off too, since asking submits nothing.
  - Only a scheduler of the lock's kind is asked. Another would know no such job.
  - Anything else is alive while its holder keeps an `fcntl` lock. The kernel drops it however the holder dies.
- A lock records the full hostname, so two hosts sharing a short name are not one node.
- Planning only reads the lock, so a dry run changes nothing. Starting a build, or submitting its job, clears a stale one.

## Isolation

- A script build, a Conda build and its solve run with `--contain`. They see no host home, current directory or temp directory.
- Bound: the recipe at `/cnt_recipe` read-only, the payload, the scratch, the inputs and micromamba. Dependency overlays are mounted with `--overlay`, so no data directory is bound.
- Micromamba is bound alone, read-only, at `/.condatainer/bin/micromamba`, and that directory goes on `PATH`. The rest of the toolchain runs on the host, so a build cannot call it and the install path stays out.
- A Conda spec file is bound alone, read-only, never its directory.
- `--contain` alone gives `/tmp` a 64 MiB memory filesystem. A work directory in the build workspace backs `/var/tmp` and the home instead, so a build is limited by disk and the workspace removes it.
- A script recipe starts in the scratch, `/cnt_tmp`. The wrapper never changes directory.
- `/tmp` is the build's scratch, the same directory as `$TMPDIR`, so a tool that hardcodes `/tmp` and a recipe that uses `$TMPDIR` share files.
- The environment is not cleaned. Host install paths, pip options that name a path or a target, and credential variables are removed. Proxy variables pass unchanged.
- A script or a Conda build gets no credential. A private source comes in as an `#INPUT:`, which the host fetches.
- A definition build keeps Apptainer's own isolation, which hides the home, the current directory and the host environment from `%post`.
  - `apptainer build` has no `--no-mount`, so a bind of an empty directory replaces the host's `/tmp`.
  - The directory is sticky and world-writable, as `/tmp` is, since a package manager drops to another user.
  - `%setup` and `%files` run on the host as the user.
- The network stays open. A script downloads, and micromamba reaches its channels.

## Sources

- The tool fetches an `#INPUT:` file, not the recipe, because it can only hash what it downloaded. The digests enter the identity.
- A script build binds the file read-only, so a recipe cannot alter a file whose digest is recorded.
- A definition build gets a copy through `%files`, added to a transient definition, and removes it before packing.
- A host variable does not reach `%post`, so every build variable it gets is written into it.
- Only a `%post` run by a shell gets them. An `export` line would break any other interpreter.
- Apptainer records the definition it was given, host paths and so likely the username among them. The record is replaced with the definition without the added lines, so one build's resources are not left in it either.
- A file keeps its original name, since tools such as `apt` tell a format by it.
- Each input has its own folder, so two files of one name do not clash.
- The file name is not recorded and enters no key.
- The fetch sits after the prebuilt check and before the installed check, so nothing is downloaded to answer a question equivalence could answer.
- It stays below the lock step. On a compute node the lock moves the workspace root, and the source directory is resolved from it.
- The prompts of asked sources are asked before the build is submitted, and the answers go to the job, so a submitted build needs no terminal.
- An answer may name a local file instead of a link. It is copied, not linked, so the build reads the bytes the digest was taken of.
- A path is made absolute where it is typed, so a submitted job finds the same file.
- `--input NAME=VALUE` replaces the source of the input called NAME, asked or not. The source of an input is the first that exists: `--input`, then an answer, then `url=`.
- A short read fails and deletes the partial file, since the digest of a truncated file is still a valid digest.
- Logs name the host only. The transport error has the request URL stripped.
- A download is retried when a try may pass: a refused or reset connection, a timeout, a temporary DNS failure, a body that ends early, an idle stall, HTTP 429 and 5xx. Any other status is final.
- An input is fetched through the proxy of the environment. Inside a scheduler job, the command puts the job's proxy there when it starts.
- A proxy that answers a CONNECT with a failure is read by its status, as a server's is. A 502 from a proxy whose own connection out failed is retried, and a 407 or 403 is not.
- Five retries in a row that got no body byte end the fetch, after about a minute. An attempt that got a byte does not count, so a link that breaks often still finishes.
- A transfer continues from the bytes held only within one run. A `.part` file of an earlier run is removed, since nothing proves it is a prefix of the same file.
- A continued request names a strong `ETag`, else `Last-Modified`, in `If-Range`. A file that changed is sent whole, and two versions are never joined.
- A server with no such validator, or that does not answer with the rest, gets the file again from byte 0. That counts as a try unless it gets past what an earlier attempt held.
- A connection not made in 10 s, and a body that sends no byte for a minute, fail the attempt. Both are retried. Neither limits a transfer that keeps arriving.
- The wait for a server's first byte is two minutes, since a server may build a file on request.
- Sources are transient and go with the workspace.

## Input overrides

- `--input` is for two cases: a mirror of the file the recipe names, and a file a person downloaded by hand because the host or its credentials refuse the tool.
- The source of an input is recorded nowhere, whether a link, a path or an answer. The manifest and the lock hold the input's name and digest.
  - A link may hold a token, and a manifest is published with the artifact.
  - A path does not reach another machine.
  - A mirror gives the same bytes, so a rebuild takes the recipe's `url=` and gets the same identity. The record would not be needed.
  - A different file cannot be found again from any record. A rebuild of it has another identity, and the person supplies the file again.
- A build that takes an override is not pulled as a prebuilt, since the bytes it names are the ones to build from. Its dependencies still pull theirs.
- An override reaches a job on standard input, as `NAME=VALUE` lines before the answers, and never on the command line: a link is a per-user secret and argv is visible on the node.
  - A line is an override when it starts with an input name and `=`. A link has a colon first and a path starts with a slash, so an answer never has that form.
  - A job gets only the overrides of the inputs its own build declares.
  - The job's command has `--input -`, and only that reads the lines. Any other command leaves standard input to its caller, such as a shell loop over a list of names.
- The job script holds the override lines and is shared like every other file here, so a group member can clean a stale lock. A link with a credential is not for `--input`: a person who cares downloads the file and passes its path.
- A refusal of an `--input` names the input and never holds the value. A name no build of the plan declares is refused with the names that are declared, and a name two builds declare is refused with both.
- `--yes` has no answer for a question that `--input` did not answer, so it is refused when the answers are collected, before anything is planned.
- `create --needed-by` takes no `--input`: its plan is several graphs, and a name could not be checked against all of them.

## Tests

- Each `#TEST:` command runs after the build script, in the same container, and the first non-zero exit fails the build with no overlay.
- A test sees the overlay as it will be loaded: an app's `bin/` first on `PATH`, the recipe's `#ENV:` variables with `{prefix}` filled, and its `activate.d` scripts sourced. A test checks what a user gets, not what the script left in its shell.
  - A tool can depend on a script, such as `openjdk` for `JAVA_HOME`. The block is the one a launch runs.
- Each test runs in its own `bash`, so one test cannot change what the next sees.
- A failed test exits the container script with its own status, so it is reported as a failed test and not as a failed build script.
- A pulled prebuilt is not tested again, since its builder ran the tests.

## Cancelling

- A cancelled build is told once, for every step and every build inside it.
- A prebuilt download tells it instead, since it knows how far it got.
- A build is cancelled only when it was told to stop. A step that was killed is a failure: the kernel kills one that runs out of memory.
- With no terminal, each step runs in a process group of its own, and a stop goes to the whole group.
  - The shell of a step waits for its program before it acts on a stop. Stopping Apptainer alone would leave the program running.
  - A step gets 5 seconds, since its work is thrown away.
  - At a terminal it stays in the terminal's group, where Ctrl-C reaches every process. A signal sent to condatainer alone can leave a program running.
  - A condatainer that is killed cannot stop its step. That is accepted: a scheduler ends what is left of a job, and one more process per step would be there for this alone.
- `ErrBuildCancelled` is a `context.Canceled`, so a command that builds on the way, such as `exec` making a missing base, exits without a second line.

## Staging and packing

- Metadata is staged in `.cnt/` beside the payload. `mksquashfs` makes one archive root per source and cannot rename one, so the staged directory is already called `.cnt`.
- The recipe is staged as fetched. A template keeps its `{{placeholder}}` tokens, so every variant shares a recipe digest and `manifest.source.placeholders` tells them apart.
- `mksquashfs` gets `-mem` of a quarter of the build's memory, at least 512 MB. Without it the cache is a quarter of the host's RAM, whatever the job's limit.
- The image is flushed to storage every 2 s while it is packed. A shared file system holds unwritten pages in the job's memory, and a pack writes faster than they drain.
- Keys are derived immediately before staging, in every backend, when everything they depend on is known.
- A script build derives them after the recipe has run. The payload key is computed right before `mksquashfs`, and a build that cannot key its payload does not pack. The payload key is not an input to identity or equivalence.
- `build.created` is stamped at staging, or taken from `SOURCE_DATE_EPOCH`. It never enters a key.
- Every `.def` build is keyed, `os` included. Its keys cover the definition and the upstream image it bootstrapped from.

## The upstream digest

- Stages are split where Apptainer splits them: at every line starting with `Bootstrap:`, inside a section too.
- Every stage's base is recorded and pinned, since a later stage is usually what the image is made of.
- A stage's `Bootstrap:` and `From:` come from its header. A `From:` inside `%post` is shell text.
- Each reference is resolved to a digest before the build and enters the identity, in stage order.
- `From:` is rewritten to name it, in the transient copy only. `/.cnt/recipe` keeps the definition byte for byte.
- A locked rebuild refuses a record whose count differs from the definition's, so no digest pins another stage.
- Without the pin, a retagged upstream would leave the identity describing bytes the image does not contain.
- Under `--store` the installed check follows the resolve, since the identity it predicts holds the digest.
- A Conda file with pip packages has no predicted identity, since a solve does not report them. It is built, and the finished build is compared.
- Resolution never fails a build. An unreachable registry records `unrecorded` and warns, so a login node behind a proxy can still build.
- A bootstrap with no upstream (`scratch`, `localimage`, `debootstrap`) records nothing, which stays distinguishable from `unrecorded`.
- A `scheme://` build synthesizes a definition, which becomes the recipe, so an image built here and a foreign one from the same URI share a recipe digest.

## Prepared output

- Every build writes to a prepared path beside the target, tagged with the lock owner, and renames it over the target.
- Beside the target so the rename cannot cross filesystems. Every build, so a truncated image is never indistinguishable from a finished one.
- `create -u` builds over the nearest copy, since a build in a farther layer would stay hidden behind it.
- The installed image is never removed first. A rename is atomic, so a reader sees the old image or the new one, and a failed rename leaves the old one.
- The rename holds the installed image's exclusive lock, since a container may start during a long build. Deleting a file that another node reads over NFS can break that reader, depending on the server.
- An installed image in use moves to the store, so an update never waits for running containers.
  - One that is free is deleted, so updates do not fill the store.
  - The same identity in use is refused. The store cannot hold one identity beside its flat copy.
  - One that cannot move sends the new build to the store, so a long build is not lost.
  - A target outside the images directories has no store, so it is refused at the start.
- The name derives from the lock owner, so stale-lock cleanup finds the orphan of a killed build.

## The container root

- Script and Conda builds install inside a container, so each has an implicit edge to the root, separate from `#DEP:`.
- The graph resolves it once before any node runs, and builds the configured default first if none is installed. The root is an ordinary `.def` recipe of type `os`.
- Only a `.def` can build the root. A root no source offers is refused, not handed to Conda, since a Conda or script build would need the root it is building.
- The install runs in a container because `$CNT_BUILD_PREFIX` is baked into the result. Shebangs, activation scripts and some RPATHs are not relocatable. The root supplies the path, not the tools.
- Packing runs on the host. Conda runs through the `internal/libexec` toolchain, not what the root carries.
- A `.def` build bootstraps its own root. Any `.def` may become someone's root, so each checks its sandbox for `/bin/bash`, asked of the container because `command -v` answers with the PATH it will run under.
- The default root is found across every image path, so a shared install's root is not rebuilt into the user's directory.

## Importing a foreign root

- `-f` also accepts a `.sif` or an Apptainer sandbox. It is a separate constructor from a definition build, since there is nothing left to fetch.
- Identity comes from the root's own record, never a fresh resolve. A missing `org.opencontainers.image.base.digest` label records `unrecorded` and does not fail.
- An import records the last stage only. The root is made of it, and Apptainer's labels name no other.
- Only `docker://` and `oras://` roots import. The rest cannot be rebuilt on a fresh machine, or have a mirror-plus-version shape the identity model cannot represent. Without Apptainer's own fetch as a safety net, the import refuses explicitly.
- Everything is repacked with `mksquashfs -all-root -no-xattrs`, because non-root ownership breaks unfreeze's single-identity mapping.
- The architecture is read from the SIF header. A mismatch with the host refuses the import.

## Graph execution

- Solving walks the graph from the index alone: transitive dependencies, cycles and order, without fetching a recipe.
- `create -f` reads `#DEP:` from the script, never from the source index.
  - A recipe named like the script's `#TARGET:` is another build. Its `#DEP:` are not used.
  - Missing dependencies install by name in the images directory. Only the script's overlay goes to `--prefix`.
- A `#DEP:` chain that returns to the name being built is a cycle, and is refused.
  - Nothing under an installed dependency is read, since none of it is needed.
- `create --needed-by` runs a graph per file and one for the names, so two graphs may need the same overlay.
  - A job this process submitted is waited for, not refused as already queued.
  - The jobs for a file's dependencies take `--layer`. The file's own job does not.
- A name no source provides is a leaf, built as Conda. Its own package tree is micromamba's, so the graph never holds it.
- A package spec of `create -n` or `-p` is one argument as typed. A comma belongs to the spec, as in `python>=3.10,<3.12`.
- An edge follows the release the plan resolved a `#DEP:` to, not the text as written, so a job waits for the build that produces what it mounts.
- Prebuilts are decided at plan time, so a pull is never queued behind a scheduler job and opens none of its build dependencies.
- Each node derives its equivalence from its recipe, placeholders and what its dependencies contribute. A dependency still to be acquired contributes the key derived for it earlier, so none has to be installed to decide.
- A dependency that is neither installed nor planned leaves the node undecided. It looks when it builds.
- The base is resolved for every script and Conda build before any node runs, because a scheduler job cannot build one on the node.
- A pull is always local.
- A build goes to the scheduler when its recipe asks for resources, or when its kind is one `build.always_submit` lists. The list takes `data`, `app`, `os` or `all`, and is empty by default.
  - A build is decided by its own kind. A build with a dependency that is a job is a job too, queued behind it, because every foreground build runs before any job is submitted.
  - A dependency that is not a job is built in the foreground first. A pulled build is never a job.
- Every build of a graph takes its lock before the first job is submitted, so one held by another run leaves nothing queued.
  - A refused submission ends the graph. The jobs before it stay, since each is a complete build of its own.
- A recipe asks for them with `#NCPU:`, `#MEM:`, `#TIME:` and `#GPU:`, or with scheduler directives. One source is read, as for a run script.
- A build ignores the container headers, which mean nothing to it, and writes its own logs.
- A build job's partition and account come from `build.partition` and `build.account`, then `scheduler.partition` and `scheduler.account`, then the scheduler's own default. A recipe's own are ignored, so one recipe runs on any cluster. Restore jobs follow the same order.
- A job starts in the directory `create` was run from, as a foreground build does. A recipe's own working directory wins. PBS would otherwise start it in `$HOME`.
- A job re-runs `create` from the name, so only a build that command can reproduce is submitted: a catalog name, or an external script or definition file.
- Conda from packages or a file, a `scheme://` definition and an import run locally.
- Flags that change what is built or where it lands travel with the job. Submission flags do not.

## Plans that are read, not run

- An image is `noarch` only when every `#INPUT:` line is, and the script never runs `micromamba`. The recipe says so, since a prebuilt is looked up before anything runs.
- A plan can be made for an architecture this machine is not, so one runner can ask what each architecture is missing.
- The architecture travels in the context. Build objects are made before the graph, and the recipe's architecture check runs while they are made.
- Every check reads it: the architectures the recipe's `#INPUT:` lines build for, the `#PH:` lists the catalog serves, the resolver, the prebuilt lookup, and which asked inputs count as questions.
- A plan-only context asks none of a recipe's questions, which are also asked while the object is made.
  - The answers choose what is downloaded, which enters identity only, so equivalence is the same without them.
- A plan says where it looked for a published copy, and whether the registry could not be reached.
  - A copy that is absent and a registry that did not answer differ: only the first means the copy is missing.
- Either kind of plan can be read, never run. A build runs where it is built, with its answers.
- The graph logs nothing about what it will do. Each step carries it: pull, job, installed, dependencies and input.
  - A command lays the steps out, so the same plan prints for every build path and for `--json`.
  - A node whose prebuilt is undecided is planned as a build, and may pull when it runs.

## Workspace

- Each producer owns one directory under the tmp root, named for the build and the lock owner. Cleanup removes only the current owner's.
- Nothing is written there before a build takes its lock. A plan holds the recipe in memory, so one that is never run leaves nothing behind.
- Every payload is written to a host directory. There is no scratch image.
- A build that must keep small files off a quota-limited filesystem points `$CNT_TMPDIR` at local scratch.
- The fast root is `config.GetTmpDir`. The stable root is the first writable data-directory `tmp`, or the fast root when none is writable.
- Conda builds and `app` scripts use the fast root. `data` scripts use the stable root.
- An external `data` build keeps its intermediates beside the target, since a multi-GB payload is least able to survive a scratch quota.
- A definition build must use the fast root, because Apptainer builds under `--fakeroot`, which NFS, Lustre, GPFS and PanFS do not support. An external `.def` cannot follow its target for the same reason.
- `APPTAINER_TMPDIR` is set to the fast root. Unset, it inherits the scheduler's often-network `TMPDIR`.
- `$CNT_TMPDIR` moves the fast root and nothing else, so speeding up a Conda build never moves the next data build onto scratch the job wipes.

## Failures

- A missing self-provisioned tool (micromamba, `mksquashfs`) fails in Go before any work starts. There is nothing to fall back to, and no reason to spend a container launch finding out.
