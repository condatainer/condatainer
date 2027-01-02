# internal/runtime/container

Turns a request for overlays into what an Apptainer launch needs.

## Overlays come as paths

- Setup takes overlay paths. Names are resolved to paths before it, by the project's resolver, so the container holds no second rule for what a name means.

## What Setup refuses

Checks run before anything is locked or mounted. Each describes a container that cannot be what the caller asked for.

- At most one writable `.img`. Only one can be the principal image, and only that one takes a write lock.
- At most one `.sif`. Its only valid use is the exec root, and two cannot both be it.
- No two images may claim one `/cnt/<name>` subtree.
- Overlays are disjoint subtrees, not stacked diffs. The later mount takes the whole subtree and the earlier one contributes nothing.
- Both would still reach `PATH` and the environment. That is a wrong container that looks like a working one, so it is an error.
- The case it catches is two builds of one name, such as a project's restored copy and a flat install.
- An `os` image and an image with no readable metadata record no prefix, so they are exempt.

## Mixed Linux systems

- Two `os` overlays of different systems mount with a warning. Each replaces the system libraries of the one below it, so programs of the lower one can fail to start.
  - It is no refusal, because some mixes work: a newer system on top of an older one often does.
- Red Hat and its rebuilds count as one system per major version, since they keep their libraries compatible within one.

## Unclean images

- A writable `.img` whose superblock is not marked clean mounts with a warning that names `overlay check`.
  - Setup never repairs it. A repair modifies an image the user only asked to open.
  - The next clean unmount sets the flag again, so the first mount after an unclean stop is the only one that can warn.

## Root selection

- Every image a command wants is named the same way, through the overlay list.
- Root is pulled out of the plain requested order first. The `os`, `app` and `data` layering runs on what is left.
- A `.sif` wins unconditionally. At most one exists, and root is its only use.
- Otherwise the first `os` entry in the requested order wins.
- An `env` never supplies a root. An environment's identity presupposes a chosen root.
- The root is run as the exec root, not mounted with `--overlay`.
- When none is found, the caller supplies the fallback.
- `Setup` cannot build a missing configured default. `internal/build` would have to import this package's caller, which is an import cycle.
- A caller that wants one built asks `HasRequestedRoot` first, and only builds the default when it answers false.
- Building it unconditionally would be wasted work, and a needless failure when the request already names a root.
- A helper launch checks the root before submitting: the project's base pin, else the configured default. That matches what the job's own `exec` resolves on the node.

## Writable overlay

- The writable overlay is the `.img`, the diff layer on top of the read-only `.sqf` overlays.
  - A directory holding `upper/` and `work/` counts as one too: `overlay create` installs into such a staging directory before packing it.
- It is mounted writable only when requested, as a bare path. Every other `.sqf` or `.img` overlay is `:ro`.
- A `:ro` or `:rw` typed on the overlay wins over `--writable`. The lock, the owner check and `CNT_CONDA_WRITABLE` follow the mode it is mounted with.
- Writable adds no `--writable` to Apptainer.

## Overlay ordering

Root selection has already run, so ordering never decides which overlay becomes root.

- First the `os` overlays, in the order requested. (or `.sif` file)
- Then `app` and `data` overlays, in the order requested.
- Then the one `env` snapshot present, autoloaded or explicit.
- The writable `.img` is always last, so it is the top layer.
- `PATH` and the variables follow this order too, with the root as the lowest layer. Any other order would run a program from under the layer the user sees on top.

## Environment

- Each image's environment comes from its embedded `runtime.json` only.
  - It is read from the archive once per process, never from the disk cache, so a stale cache cannot change what a container gets.
  - The manifest is never opened here, so provenance can grow without slowing every mount.
  - There is no fallback to the manifest for an older image.
- Host variables naming host paths or installs are removed before launch (`hostenv.go`).
  - They are TLS certificate files, language homes and library paths, compile paths, conda and `LD_PRELOAD`.
  - They would point at files absent from the container.
  - Only the inherited environment is cleaned. Variables set by shell startup files inside the container stay.
  - `HOME`, `TMPDIR` and proxy variables are kept.
  - A variable that only moves a package folder out of the home directory, such as `R_LIBS_USER` or `GOPATH`, is removed only for a build or with an environment mounted.
    - With an environment, packages belong in it. Without one, removing the variable sends them back to a home directory that is often small.
  - A build also loses the pip options that name a host path or another target. A wheel from a local folder would be recorded with a link that no other machine has.
  - `PIP_INDEX_URL` and `PIP_EXTRA_INDEX_URL` are kept. A site without internet needs its own index.
- `PYTHONNOUSERSITE=1` is set whenever an environment is mounted.
  - A package in `~/.local` hides the one of the environment, and pip skips installing what it finds there. Neither is noticed until someone else runs the code.
  - It is set at launch and not written to a `.env`, so it also covers an overlay made earlier and a Python installed later.
  - A `.env` that sets or unsets it wins. Other languages have no default: a wrong place is noticed at once there, or is rare.
- A launch sets what a condatainer inside reads as its own variables, not only as inherited ones (`KeptHostEnv`). `--cleanenv` and `--containall` clear the inherited ones only.
  - Without the job's variables, a condatainer inside does not know that it is in a job, which scheduler runs it, or its size.
  - Without `TMPDIR` and the scheduler's own, programs write to `/tmp`. Where that is a tmpfs, it uses the job's memory.
  - Without its own settings, it falls back to the default folders and can write to the wrong config.
  - The rest is cleared, since that is what the flag asks for. Other thread variables are a user's own: the math libraries follow `OMP_NUM_THREADS`.
  - A name given to `--no-env` or set through `APPTAINERENV_` is left alone.
- Apptainer must evaluate the environment, since `PATH` is built from a value it expands.
  - `exec` and `e` refuse `--no-eval` and `--compat`, which includes it. The variables that act as these flags are removed.
  - Other Apptainer flags pass through, since they leave the launch working.
- A bad image never blocks a mount. One with no readable document mounts and contributes nothing.
- An image built for another architecture is mounted, contributes nothing and warns.
  - `runtime.json` is already in hand, so the check is a string comparison.
  - Without it a wrong-architecture image mounts cleanly and fails somewhere the cause is unrecognizable.
  - Only a recipe whose `#INPUT:` lines are all `arch=noarch` is portable.
- One predicate decides which images reach `PATH` and activation.
- An overlay cannot set `PATH`. One that does is warned about, since the built value would replace it unnoticed.
- `PATH` gets no existence check. A missing entry is harmless, and checking would cost an archive read per image per invocation.

## Activation

- A conda package's `etc/conda/activate.d/*.sh` are its own activation scripts. They are sourced by default, as a real `conda activate` would.
- The command is wrapped in one `bash -c` to source them, since Apptainer's `--env` is a static list.
- Only activation is replayed. There is no deactivate.
  - A run mounts, executes once and exits, so there is nothing to switch away from or restore.
- `mm` is a bash function in the run wrapper, exported with `export -f`, so a bash started under it has `mm` with no rc setup.
  - zsh, fish and a shell that a tool starts through `sh` do not import an exported function. Their `mm` comes from the rc setup.
- `conda-meta/state.json` and `etc/conda/envvars/*.json` also set environment variables. They are left unread on purpose.
  - They are rare. Not all os overlays have the json parser.

## Binds

- A container path is bound once, and the later bind wins whatever its host, so an explicit remap or `ro` replaces an automatic bind, as a later overlay does.
- Order: automatic binds, then configured `bind`, then `CNT_BIND`, then `#BIND:`, then `--bind`. The script's directory and the project root of a run are automatic.
- `CNT_BIND` adds to the configured list, where `CNT_CONFIG_BIND` replaces it. Entries are `|`-separated, since a bind holds `:`.
- Configured binds apply to runs, never to builds, so a build does not depend on the host's binds.
- An isolated launch is a build's. It binds only what the caller lists, and not the current directory, `$SCRATCH`, temp directories, data directories or the executable.
  - It adds `--contain` and `--workdir`. `--contain` alone gives `/tmp` a small memory filesystem, and a work directory puts `/tmp`, `/var/tmp` and the home on disk, empty. A caller's bind on `/tmp` replaces the work directory's.
  - It removes the host's credential variables by name: `*_TOKEN`, `*_SECRET`, `*_PASSWORD`, `*_API_KEY`, `AWS_*` and `SSH_AUTH_SOCK`. The list is best effort.
  - It does not clean the environment. A tool relies on `LANG`, certificate paths and the proxy variables.
  - A replaced `HOME` is not carried in, since the real home stays out.
  - The toolchain is not bound at `/.condatainer/libexec`. A build binds the one tool it calls.
- A `--bind` to the container path of a `#BIND:` line replaces it, and the rest of that line's variables are not checked. So a flag can stand in for a line whose host variable is not set.
- A `#BIND:` is filled in where the container starts. A submission checks no variable, since one may exist only on the node.
- A `--bind` is never filled in. The user's own shell has read it.
- An automatic bind behind a symlink is bound at its real path and at the named one: the current directory, the script's directory, the project root, `$SCRATCH` and the temp directories.
  - The command or the variable still holds the named one, and the folder with the link may not be mounted.
  - One that is not there is skipped. A site profile may set it on hosts that do not have it.
- `/` is not bound as an automatic bind.
- The current directory, the script's directory and the project root are refused with a comma or a colon in the path, at which Apptainer splits a bind. One with a comma passes when a parent is mounted.
- A host path is followed through symlinks. A written container path is kept as written, and the target is not bound a second time.
- `ro` on a bind whose container path is a link cannot be relied on. When the folder holding the link is mounted, the link is already there. Protecting files takes a read-only bind of their real path.
- `#WRITABLE:` is a flag, read from the script that runs. A job re-reads it, so it is never forwarded as a flag.
- A configured bind that is no bind, cannot be filled in, or names a missing host path is skipped. One config serves hosts that differ.
- It is checked when a container starts, not when it is set, since a value differs between hosts and sessions.
- Any other missing host path is left to Apptainer, which stops the launch.
- With a conda environment mounted, the self-provisioned toolchain directory is bound at the same path as on the host.
  - In-container `mm` and `env` then find `micromamba`, without the base image carrying one.
- It is also bound for nested running, since apptainer needs its binary and libraries at the host path.
- With `HOME` replaced, the container gets `--home <replacement>`, because Apptainer's default home is the passwd home and ignores `$HOME`. A `--home` the caller passes wins.
- With `HOME` replaced, the real home is bound read-only at its own path. A nested call reads the config there through `CNT_REAL_HOME`.
  - Skipped when the replacement is inside the real home or the reverse. The config directory is then bound alone.
- The executable is bound at `/.condatainer/bin`, not under `/usr/bin`. A bind there puts a mount boundary inside the directory `dpkg` unpacks into, and `dpkg` then refuses every package.
- Everything CondaTainer binds at the root of a container goes under the one hidden directory `/.condatainer`, so the root gains one entry.
  - The executable is under `bin` and the host-run relay under `host`.
  - It is not `/.cnt`, which is the image's own metadata.

## Nested running

- Every container binds the toolchain, `libexec/`, whole at `/.condatainer/libexec`, when it is installed. There is no setting to leave it out.
  - It sits under `/.condatainer` with the executable, so the container root gains no entry of its own.
  - Nothing is built or mounted for it.
- The container gets `CNT_LIBEXEC=/.condatainer/libexec`. A condatainer inside finds the toolchain through it, as it does on the host.
  - So everything inside uses that toolchain: containers it starts, freeze, unfreeze and the other mount jobs.
  - A per-user install has no root for a condatainer inside to find the toolchain from, so the variable is always set.
- A container started with no toolchain installed has no apptainer. The error says to install it on the host and start the container again.

## GPU detection

- NVIDIA is detected by `/dev/nvidiactl`, AMD by `/dev/kfd`.
- A declared GPU always forces detection. `autoload_gpu` only decides use that declared none, such as a hand-typed `exec`.
- It defaults on, because the two failures differ.
  - Off, a user on a GPU node silently gets no GPU, and nothing points at `--load-gpu`.
  - On, the bad case is a loaded driver with an unusable GPU. `--nv` then fails loudly at container creation.

## Writable and snapshot environment overlay as a pair

- A freeze turns a writable `env.img` into an immutable `env` `.sqf`, and the `.img` is then thin. The two are one environment, loaded together.
  - Alone, the `.img` looks nearly empty and the snapshot is stale. Neither is the environment.
  - Everything that reads an environment reads the pair, so no consumer under-reports.
  - A freeze packs the pair, so the new snapshot holds both.
- The snapshot goes underneath before the `.img`'s first write.
  - Otherwise `fuse-overlayfs` marks a new directory opaque, and the mark hides the snapshot's copy for good.
- Ownership differs between the two, and that decides the layout.
  - Apptainer mounts a `.sqf` with `squashfuse_ll -o` overriding uid and gid. Whoever mounts it owns every file, so a snapshot is safe to share.
  - The `.img` is ext3 and keeps the uid and gid of whoever wrote it. Another user gets permission denied, and no mount option fixes that.
  - It also has one writer at a time.
- So the `.img` is per user and the snapshot is shared.
  - `env-<user>.img` is preferred over `env.img`.
  - The snapshot is `<stem>.sqf`, the `.img` name without `-<user>`. `env-alice.img` and `env.img` share `env.sqf`.
  - A per-user snapshot would buy nothing, since the override already removes the ownership problem.
- A file in the snapshot slot that is not an `env` snapshot pairs nothing. Guessing another file is the mistake to avoid, and a freeze must never replace an unrelated file.
- A snapshot with no `.img` is valid. A missing `.img` named directly is an error, never swapped for the `.sqf` beside it.
- The pair lookup lives here to avoid import cycles.
  - `container` depends on `internal/artifact/compare`, which depends on `key`, which depends on `conda`.
  - `internal/helper` imports `internal/project`.
