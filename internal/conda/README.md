# internal/conda

## Release of a name

- A version is chosen by `module.Complete` over a pool of the listed versions, the same engine that completes installed overlays and recipes. `create` and `run` do not disagree.
- Only the package's own name has versions in the pool, so a name with a slash never completes into another package.
- A name that no listed version answers is `ErrNoRelease`. A package no channel carries is `ErrNoPackage`. Neither carries the name: the caller adds it.
- Only the first channel that has the package to install is read, as an install resolves it.
- Only files with the `main` label and without `broken` count. anaconda.org lists every file, and a channel serves only these under its plain name.
- A pre-release is taken only when no release answers. One on `main` can need a package that is not, such as NumPy's `_numpy_rc`.
  - Conda writes `a1` and `b2` for pre-releases, so they count here and not in `CompareVersions`.

## In-container isolation

- `CNT_CONDA_ROOT` identifies the mounted environment. Mutations also need `CNT_CONDA_WRITABLE=1`.
- Micromamba is found with `toolpath.Resolve`, not a fixed path. A base image is not required to carry one.
  - libexec's provisioned copy is found first.
  - That works only because `Setup` binds `libexec.Dir()` into the container when an environment is mounted.
  - This package cannot make that bind itself, since it already runs inside the container.
- `CONDA_PREFIX` and `MAMBA_ROOT_PREFIX` are reset to the mounted environment for every command.
- Ambient Conda and Micromamba prefix and rc variables are removed.
- `install` and `update` also get `--prefix`. The `name:` of an environment file wins over the variables, and only an option wins over it.
- With `/cnt_env/.condarc`, Micromamba runs with `--rc-file`. Without it, `--no-rc` during creation.
- The first install uses explicit project channels, then saves them to `.condarc` after success.
- User arguments are forwarded unchanged. Micromamba owns transaction locking.
- A stop sends Micromamba SIGINT, the only signal it rolls back on. SIGTERM ends it at once and leaves a partial install.
  - It exits with 0 after a rollback, so the cancelled context decides whether a command failed.
  - It gets 20 seconds, less than the 25 that `_supervise` gives what runs in a container.
  - With no terminal it has a process group of its own. A SIGTERM to the group of the command would end the rollback.

## Reactivation

- `ReactivateScript` only returns text for the caller to `eval`.
  - A subprocess can never reach back into its parent's shell, so re-running `activate.d` is the caller's act.
- It mirrors conda's own reactivate: deactivate scripts in reverse order, then activate scripts in forward order.
- It is its own small implementation. `internal/conda` cannot import `internal/runtime/container`, because `container` depends on `internal/artifact/key`, which depends on `conda`.
- It takes a `Shell` because fish needs different syntax, not different words.
  - Fish has no `VAR=val cmd` form, so `CONDA_PREFIX` is scoped with a `begin; set -lx ...; end` block.
  - Fish also changes which hooks are considered. Conda uses `.fish` for fish and `.sh` for everything else.
  - A bash-only hook is skipped under fish instead of being fed to fish's parser as invalid syntax.

## Shell hook

- `mm` is a function. Only a function changes the environment of the shell that called it.
- `env hook` is the one `env` command that succeeds outside a container.
  - It runs at the start of every shell, so a login on the host prints nothing and exits 0.
- zsh binds the completion only when `compdef` exists. A `.zshrc` that runs `compinit` after the block would otherwise fail on every start.

## Reading a paired image

- The host-side reads take exactly the path they are given. They never decide whether a pairing applies.
- A writable `.img` paired with a frozen snapshot holds only the newest delta in its own `conda-meta`.
  - Reading it alone reports most of the environment as missing.
- Knowing whether a path has a pair needs `container.LookupSnapshot`, which this package cannot import.
- `container.PairedPackages` and `PairedInfo` make that decision and call the right function here. Callers use those.
- `ReadCondaInfoMerged` treats the two histories as one log, since the `.img`'s is the continuation of the snapshot's.

## Reading an environment without a container

- `overlay export` and the record of a build read the same files with the same code, so they cannot disagree.
- An image is read without a mount: `debugfs` for an `.img`, `unsquashfs` for a `.sqf`.
- Only the environment's own Python counts. A folder of an older Python can still hold packages that nothing loads.
- An `.img` is put on top of its snapshot file by file, with its deletions. Both forms of a deletion count, since the host's overlay driver chooses one.
- A module gives the lists of its build as they are. Only the build knew the exact file of a pip package.
  - An `.img` or a frozen environment has just `<name>==<version>` for a package from an index.
- An overlay from a recipe is refused, also with a Conda environment inside. The list would be only a part of it.

## The two exports

- A Conda app embeds `explicit.txt` and `environment.yml`, read from the environment that was installed, not from a second solve.
- Together they are the artifact's identity and equivalence. `sha256sum` on either reproduces a key by hand.
- The aim is that two overlays with different packages never share an identity. Building one again is best effort, since a server can drop a package.
  - An overlay that is pushed or copied keeps the exact files.
- Both are written from the files of the environment, by one piece of code. `micromamba env export` is not used for them, nor for `overlay export` and `env export`.
  - It leaves the `pip` packages out of an explicit list, and gives one from Git by its version only.
  - It prints only the MD5 of a package.
  - A Micromamba upgrade that reorders or re-spaces its output would move every later key.
- `name:` and `prefix:` are left out. They describe a local environment, not the packages.
- The channel set is the one of the packages. Only the order is corrected, into the configured priority.
  - A channel used but not configured, such as a mirror, is appended after the known ones, not dropped.
  - Adding an unused channel to a site's config changes no key.
- The asymmetry is intended. A build string moves identity but not equivalence. A version moves both.
  - `numpy=1.26.4` built against MKL and OpenBLAS are equivalent, and identity tells them apart for anyone who needs it.
- The SHA-256 after a Conda link is for the restore. The file name already has the version and the build.
  - It is written as `#<sha256>`. Micromamba does not check `#sha256=<sha256>`, the form of pip.
- No login is written: the user and the query of a link are left out, and so is the token of a Conda channel. An overlay can be pushed to a registry.

## Packages from pip

- `explicit.txt` has one `pip <name> @ <link>` line for each. Two overlays that differ only in them would otherwise share an identity.
- It starts with `@CONDATAINER-EXPLICIT`, so that Conda and Micromamba refuse it. They would leave out the `pip` packages of a list they can read, and report success.
  - The list in an overlay always starts so, also without `pip` packages. There is one form to hash.
  - `overlay export -e` writes `@EXPLICIT` when there are no `pip` packages, since any tool can then use the list.
  - `create -f` and `env install -f` take Conda's own `@EXPLICIT` list too.
- A package is from pip when its record in `site-packages` is in no `conda-meta` file.
- That record has no link for a package from an index, so a build sets `PIP_REPORT`, and the exact file comes from there.
  - pip before 22.2 writes no report. The line is then `<name>==<version>`, or the Git address and commit.
  - The record decides what is installed, and the report only adds the link. A second pip in the same build can write over the report.
- `environment.yml` lists a package by its version when the file is on PyPI, and by its link otherwise.
  - Two Git commits can have one version, and they do not replace each other.
  - The link alone decides, not how the package was asked for. A restore asks for every package by its link, and must write the same file.
- A package from a local path has no line that another machine can use.
  - `create -f` refuses one in the file, and a requirements file too. The build sees only the Conda file, and records it as its source.
  - One that arrives another way, such as a wheel folder set through `APPTAINERENV_`, leaves the overlay without the two lists and without keys.
- Micromamba gets the Conda packages as a plain `@EXPLICIT` list, and pip runs after it, in a build and in `env install`.
  - `--no-deps`, since the list already has every package.
  - pip checks the SHA-256 in a link, and Micromamba the one after a Conda link.
  - Micromamba exits with 0 when a person answers "no". pip runs only when the Conda packages of the list are there.
- A package compiled at the install can differ between machines and keep its identity.
