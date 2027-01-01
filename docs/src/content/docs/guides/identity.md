---
title: Identity and Equivalence
description: Tell two builds of the same overlay apart, and know when one can replace the other.
---

Two builds of `salmon/2.7.0` can differ. If you create it today and a colleague creates it next month, Conda may install newer libraries for it. Every overlay therefore has two keys, which are calculated when it is built:

- **Identity** names one exact build. Two overlays with the same identity were built from the same things.
- **Equivalence** names a group of builds that can replace each other. They differ only in small ways that are unlikely to change a result.

CondaTainer uses the keys when it chooses an overlay for you. See [Where the keys are used](#where-the-keys-are-used).

## See the keys

```bash
condatainer inspect salmon/2.7.0
```

```text
Keys
  Overlay:       salmon/2.7.0
  Identity:      conda-explicit-v1@sha256:97ad81617e41...
  Equivalence:   conda-environment-v1@sha256:21ebd057f50f...
```

- The part before `@` is the rule that the key was calculated with. The rule depends on the type of overlay.
- Other commands show only the start of the identity, such as `salmon/2.7.0@97ad81617e41`.
- An overlay built from a build script also has a `Payload` key, calculated from the files in it. `condatainer inspect --validate` uses it to find files that changed after the build.

The next sections show which changes give a new build another key, for each type of overlay.

## Conda packages

This is an overlay such as `salmon/2.7.0`, or one you build from a Conda file. Conda installs the package you ask for and the libraries it needs. All of them count, not only the one you asked for. Python packages that a Conda file installs with `pip` count too.

| What changed | Identity | Equivalence |
|---|---|---|
| A library was rebuilt, with the same version | Changes | Same |
| A package or library has another version | Changes | Changes |
| A `pip` package has another version or Git commit | Changes | Changes |
| The Conda channels | Changes | Changes |

For example, `libgcc` 16.2.0 is a library of Salmon. A new build of `libgcc` 16.2.0 gives an equivalent overlay, and `libgcc` 16.3.0 does not.

### The list behind the identity

The identity of a Conda overlay is the SHA-256 checksum, a fingerprint, of a list of its exact packages. To see the packages of an overlay, such as `tools.sqf`:

```bash
condatainer overlay export tools.sqf -e
```

```text
@CONDATAINER-EXPLICIT
https://conda.anaconda.org/conda-forge/linux-64/bzip2-1.0.8-hda65f42_10.conda#1a0d382c515e...
https://conda.anaconda.org/conda-forge/linux-64/libffi-3.7.0-h81df57d_1.conda#c8c7583ef063...
...
pip cowsay @ https://files.pythonhosted.org/.../cowsay-6.1-py3-none-any.whl#sha256=274b1e6fc1b9...
pip six @ git+https://github.com/benjaminp/six@ebd9b3af9024...
```

- A Conda package has its address and the checksum of its file.
- A `pip` package has a line that starts with `pip`, with the address and checksum of its file, or its Git commit.

This is an extended form of Conda's explicit list, with the `pip` packages added. Only `condatainer` can read it. For `conda` and `micromamba`, [export an `environment.yml`](environments.md#export-the-conda-environment).

An overlay without `pip` packages gives a normal Conda list, which starts with `@EXPLICIT`.

## Data and apps from a recipe

A recipe is a build script. Most data overlays, such as `grch38/salmon/2.7.0/gencode47-k31`, are built from one, and so are some apps.

| What changed | Identity | Equivalence |
|---|---|---|
| A comment in the recipe | Same | Same |
| A command in the recipe | Changes | Changes |
| A variable that the overlay sets (`#ENV:`) | Changes | Changes |
| A file that the recipe downloads (`#INPUT:`) | Changes | Same |
| The CPU type, such as `amd64` | Changes | Same |

- Equivalence does not look at downloaded files. If the website replaces a file at the same address, the new build is still equivalent to the old one.
- An overlay marked `noarch` works on every CPU type, so the CPU type is not part of its identity.

### Overlays used in the build

A data overlay is often built with other overlays. The index `grch38/salmon/2.7.0/gencode47-k31` is built with `salmon/2.7.0`, from the transcripts in `grch38/transcript/gencode/47`. Another build of any of them always changes the identity. For equivalence, it depends on what the overlay is:

| Overlay used in the build | Equivalence changes when |
|---|---|
| Data, such as the transcripts | It is replaced by one that is not equivalent |
| An app in the name, such as `salmon/2.7.0` | Its version changes |
| An app that is not in the name, such as `samtools` | Never |

## OS overlays

An OS overlay, such as `ubuntu24/base`, is built from an Apptainer definition file (`.def`) or from an image, such as `docker://ubuntu:24.04`.

| What changed | Identity | Equivalence |
|---|---|---|
| A comment in the definition | Same | Same |
| A command in the definition | Changes | Changes |
| `ubuntu:24.04` now points to a newer image (another digest) | Changes | Same |
| The definition starts from `ubuntu:26.04` instead | Changes | Changes |
| A file that it downloads (`#INPUT:`) | Changes | Same |
| The CPU type | Changes | Same |

A tag such as `ubuntu:24.04` is a name that can point to a newer image later, for example after a security update. The digest is the fingerprint of the exact image.

## Frozen environments

A frozen environment, `env.sqf`, has no recipe. Both keys are calculated from the files in it, so they are always the same. When any file changes, both keys change, and no other build can replace it. Keep a copy of the file, or [push it to a registry](project.mdx#push-the-overlays).

## Where the keys are used

- **Projects:** A [project](project.mdx) records the exact build of each overlay that your scripts use. By default, it also accepts an equivalent build. To accept only the exact one, see [Exact or equivalent builds](project-details.mdx#exact-or-equivalent-builds).
- **Prebuilt overlays:** For a recipe, `create` first looks for an equivalent overlay to download, and builds one when there is none. To always build, add `--no-prebuilt`.
- **The store:** Several builds of one name can be installed at once. One has the plain name, and the others are kept in [the store](layers.mdx#several-builds-of-one-name) under their identity. `condatainer store list` shows them all.
