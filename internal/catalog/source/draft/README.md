# internal/catalog/source/draft

Writes a recipe for a project from its latest release, for `source draft`.

## Decisions

- It takes projects, not links to files. A project gives a list of versions, which is what makes a recipe worth keeping.
- A guess that would be silent is a refusal or a warning, since a manager checks the result.
  - Several programs in one release are listed, and none is taken.
  - A layout that is not recognized is written with a plain unpack step and a warning. `create --from` refuses it, since its user has no recipe to finish.
- amd64 is chosen first on any machine, so a project gives the same recipe everywhere.
- On GitHub a musl build is tried first and kept only when it is self-contained. The inspection decides, not the name.
- On npm a musl build is tried last. npm packages there ask for the musl loader, which the container does not have.
- A `baseline` build is for a CPU without AVX2. It is tried last, since it is the same program made slower.
- The arm64 file is found by comparing names with the CPU taken out. It is never built from the amd64 name, since a project mixes words such as `x86_64` and `arm64`.
- The arm64 file is downloaded and inspected too. No arm64 machine tests the recipe, so this is its only check.
- One unpack step serves both architectures, so an arm64 file with another layout is left out with a warning.
- GitLab, Codeberg and Gitea versions come from the tags of the repository, since `source update` has no source of its own for them.
- A GitLab file on GitLab uses the direct address, whose version is written plainly. A file elsewhere uses its own, since the direct address stops at a page that asks first.
- A file whose link lacks the version is left out, such as one of a CI job. The recipe could not find the next version of it.
- An npm package with no build for each CPU is JavaScript. npm installs it, with Node from Conda, since its tarball lacks its dependencies.
- Only the builds that share a scope or a name with the package count. A JavaScript app also depends on builds of other projects.
- `min=` is the version drafted. An older release may name its files in another way, and nothing has checked it.
- An app that Conda has is a warning. A Conda build can behave differently, and a shared name does not make a shared package.
