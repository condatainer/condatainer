# build/archive

Reads the archive or the program an app ships as, and gives the shell step that unpacks it.

## Place

- It is under `build` because its result is a build step. No source is involved, so it is not under `catalog`.
- It imports only `build/recipe` and `utils`, so `build` and `catalog/source` can both import it without a cycle.
- It does not know the host a file came from. The caller downloads.

## Layouts

- Only a short list of layouts is matched, and the first that fits is taken. Anything else is refused, since a wrong guess is an overlay that fails when it runs.
- An archive with no `bin` folder goes to `bin` whole. Nothing in it says which programs a user needs, and a program finds the files beside it.
  - What it exposes is harmless: an environment's own programs come first on `PATH`.
- A user who names the programs gets the folder in `lib` and a link to each one, since the other files must stay off `PATH`.
- A pattern picks among the programs alone, and the step holds the names it found. A recipe then says what it exposes.
- A choice is refused where it would be ignored: a bare program, and an archive with its own `bin`.
- Scripts alone count only when one has the app's name or was chosen. A source archive holds scripts and text too.
- A shared library with its execute bit set is not a program. Many archives set the bit on every file.
- A program at the top that cannot run is ignored when others can, such as a `.dll`. The app's own program is refused instead.
- The top folder is a `*` in the unpack step. Its name often holds the version and the CPU, and one step serves every version and both architectures.
- One program whose own name holds the CPU takes the app's name, as `codex-x86_64-unknown-linux-musl` does. A command that changes with the machine is no use in a script, and one step could not serve both CPUs.
- A path that starts with `./` strips one folder more, since GNU tar counts the `.`.
- The whole archive is read before anything is decided, so a cut download is refused.

## Recipe text

- A link with a query or a password becomes a `prompt=`. It may hold a secret, and the recipe is embedded in an image that can be shared.
- A recipe with no `#TARGET:` says `#TYPE: app`, so a name with three parts is not taken for data.

## Programs

- Only the programs that go to `bin` are checked. An app can carry files for other systems that it never runs.
- What the program says is checked against its file name, and a difference is refused.
- A program that asks for `/lib/ld-musl-*` is refused, since the container root is glibc. A static musl program has no loader and passes.
- The ELF header is read from the stream. `debug/elf` needs random access, and would hold the whole program in memory.
- The loader's name is looked for in the first 64 MiB, which bounds the memory a crafted file can take.

## Types

- `.tar.xz` goes through the `xz` program, since Go's standard library does not read it.
