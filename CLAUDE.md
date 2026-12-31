# CLAUDE.md

CondaTainer is an HPC CLI that packs Conda environments into single image files (SquashFS/OverlayFS) via Apptainer and Micromamba, to avoid inode quotas.

## Commands

```bash
make build          # bin/condatainer_go, CGO_ENABLED=0 (bind-mounted into old-glibc containers)
make test           # go test ./...
go test -v ./internal/build -run TestParseScriptMetadata
```

- Tests skip when `mksquashfs`, `squashfuse` or `fuse-overlayfs` are missing. They look in the libexec of `CNT_LIBEXEC`, else `$CNT_ROOT/libexec`, before `PATH`. A test binary calls `testenv.Isolate()` or `testenv.LibexecOnPath()` in `TestMain` for that.
- Tests that read config call `testenv.Isolate()` in `TestMain`. The root dir is cached, so isolating later is too late.
- `go test` needs no environment isolation, since a test binary isolates itself. To isolate a manual run of the built tool, set `CNT_ROOT` and the `XDG_*` variables to scratch directories.
- Export `GOCACHE=$(go env GOCACHE)` before changing `XDG_CACHE_HOME`. Go keeps its build cache there when `GOCACHE` is unset, so a scratch `XDG_CACHE_HOME` makes every build and test run start cold. `staticcheck` and `gopls` cache there too.
- Tests that need the toolchain skip without it, which makes a run fast. `go test -skip <regex>` and `-run <regex>` select the rest.
- `gopls` and `staticcheck` are in `$(go env GOPATH)/bin`, which is not on `PATH`. After editing Go files, run `staticcheck ./...` and `gopls check` on the files changed. Each reports what the other misses.
- `golang.org/x/crypto` is replaced by `github.com/condatainer/x-crypto`. A workflow bumps it.

## Architecture

- CLI: cobra. `main.go` calls `cmd.Execute()`. Commands live in `cmd/` and delegate to `internal/`. See the `cmd/` layout rule under Code rules.
- `internal/artifact/`: what an image embeds. Identity, manifests, equivalence comparison. The root holds the payload `Type`.
- `build/`: name/version to a Conda, Script or Def build. Dependency graphs, remote scripts, the `#TYPE:` and `#TARGET:` readers, and the rules a build's `#DEP:` answers to.
- `catalog/`: sources and their index. Resolves what a person typed to a recipe.
- `conda/`: the Conda environment mounted at `/cnt_env`, and package search.
- `config/`: layered config (flags > env > user > extra-root > cnt-root > defaults) and data directory search.
- `settings/`: the registry of config keys. A package declares the keys it reads and reads them through typed handles.
- `credential/`: per-layer `credentials.json` for registry logins and recipe-source tokens. Lookup and file permissions.
- `helper/`: helper service jobs and their run history.
- `image/`: overlay CRUD (ext3, SquashFS, sif), freeze, resize, locking.
- `libexec/`: self-provisioned toolchain: micromamba, and the Apptainer bundle (`apptainer`, `mksquashfs`, `squashfuse_ll`, `fuse-overlayfs`, `fuse2fs`) downloaded from the `condatainer/libexec` release.
- `lifecycle/`: the releases at which a name was added, deprecated and retired, the check on them, and the running client's release.
- `logging/`: context-carried logger and raw-output writer.
- `module/`: a module name (`samtools/1.22`) and a dependency on one: normalizing, the character rule, and the `#DEP:` version family and range.
- `notation/`: the `#KEY: value options ## comment` header lines. Finds where a header block ends, scans it, checks the shebang and decodes each line into a reader's struct.
- `project/`: `cnt-lock/`, a project's pinned identities and vendored recipes.
- `registry/`: OCI transport. Publish, resolve, verify, pull, login.
- `report/`: the `--json` document of the overlay commands, and the record parts they share.
- `runtime/`: `apptainer/` wrapper, `container/` setup, `exec/`, `proxy/` for compute nodes.
- `scheduler/`: SLURM, PBS, LSF, HTCondor. Detection, directives, translation.
- `shell/`: the setup in a user's rc files: `PATH`, completion and the `mm` hook, as a marked block.
- `server/`: dashboard HTTP server. `store/`: immutable overflow store, addressed by name plus key.
- `toolpath/`: finds a runnable path for a host tool. 
- `utils/`: console output, files, downloads, version parsing. `utils/units`: duration and memory size parsing and formatting.

## Domain rules

**Root and layering.** Any `os` overlay can be the container root at runtime.

- It is a per-invocation choice, not a declared type.
- `config default_distro` names an ordinary `os` artifact.
- Apptainer and Micromamba come from `internal/libexec`, never from the root.
- Two overlays claiming one `/cnt/<name>` prefix is refused, not merged.

**Publishing.** What may be pushed depends on who can pull it.

- Each endpoint declares `audience`: `public` (default) or `restricted`.
- The decision reads the embedded manifest, never the filename.
- `push` refuses. No flag overrides a refusal.

**Data directories.** Reads go nearest-first and writes furthest-first: scratch, user, extra-root, cnt-root.

**Locking.** `exec`/`run` hold a shared `fcntl` lock on `.sqf`/`.sif` files. `remove` probes an exclusive lock first.

- An unwritable image is protected. It is never modified or removed. `chmod a-w` pins one.
- `create --update` and `store use` move an overlay in use into the store. They never delete one.
- A write lock opens `O_RDWR`, not `O_RDONLY`.

## Code rules

- **Errors: sentinels by default.** A package-level `ErrX`, wrapped with `%w`, matched with `errors.Is`.
- Use a struct only when a caller must read a field (`apptainer.ApptainerError`, `scheduler.SubmissionError`).
- Console output: `utils.PrintMessage`, `PrintWarning`, `PrintError`, `PrintDebug`.
- Use absolute paths and `config.Get*Dir()` for standard locations.
- Create files and dirs with `utils.CreateFileWritable`, `MkdirAllShared`, `MakeExecutable`. Never a bare `os.Chmod(path, utils.Perm*)`.
- Global config singleton: `config.Global`.
- **`cmd/` layout.** Every subcommand has its own source file and test file.
  - A top-level command is `<name>.go`. A group member is `<group>_<name>.go`. Its test sits beside it.
  - A hidden command's file puts `internal` after the family it belongs to: `_proxy_daemon` is `proxy_internal_daemon.go`, `_proxy_relay` is `proxy_internal_relay.go`.
  - A command file reads in this order: command var, flag vars, `init()` with this command's flags, `runXxx`, helpers.
  - A group file holds the group var, an `init()` that adds the group to root and lists every member in one `AddCommand`, and helpers shared by several members.
  - A member file never calls `AddCommand` on its group.
  - A helper used by one command lives in that command's file.
- A command that writes a job script calling condatainer back must repeat the flags that matter. `run`, `create`, `project restore` and `helper run` keep a rule table (`runFlagUses`, `createJobRules`, `restoreJobRules`, `helper.RunFlagRoutes`), and a test fails when a flag has no rule.
- After editing Go files, run `gofmt -l .` and fix what it lists with `gofmt -w`.

## Writing rules

Three places, three jobs.

**Comments say what the code does.**

- Behavior first. Give a reason only where the behavior would look wrong without it, in a clause.
- A function comment over 6 lines is a mistake, unless the function branches and each branch decides something.
- Self-contained. Never point at a README, a plan, a doc page or another file of this project.
- A link to an external service's own API documentation is fine, next to the code that follows it.
- No measurements, hosts or incidents. State the rule the incident taught.
- No comparisons to other tools.
- Never argue with an objection nobody made.
- Present tense only. No "previously", no "no longer".

**CLI help and user docs say what a user does and sees.**

- Commands, flags, output, and the correct form to write.
- A refusal is stated only when a user could not guess it from the form, with how to proceed. Never list the internal checks.
- Never a design argument or how it works inside. State the rule and its consequence.
- Cobra `Long` replaces `Short` in `--help`, so `Long` must stand alone. No `Example` on group commands.
- Terminal text fits a terminal of 80 columns, so every line is not greater than 80 columns.
  - A command line in `Usage` or `Example` is never wrapped, so it may be longer.
  - A flag's help may be longer, since the terminal wraps it. Keep it clear and concise.
  - A longer line wraps and breaks its bullet. Never hard-wrap a sentence to fix it.
  - Write short sentences, one fact per bullet.
  - A bullet list in help has at most 6 bullets. Cut the minor ones or group related ones.
  - A table on a terminal fits its width, down to a minimum. Piped output is never cut.
  - In an `Example`, never wrap a command. A comment is optional.
    - A comment says the result or when to use it. Skip one that is obvious or repeats the flag's help.
    - Comment alike lines alike within a block.
    - A comment trails its command when the line fits. Trailing comments in a block start in one column.
    - A comment that would make the line too long goes on the line above its command.
    - A block where most comments go above puts all of them above.

**A package `README.md` records decisions.**

- The decision, the constraint behind it, and orderings that are load bearing.
- Never a description of what the code does. It cannot be kept in sync.
- External limits and the values chosen against them belong here, with the reason.
- Short bullets. One fact per bullet, one short sentence each.

## Editing

Every comment, doc and README describes the present.

- Edit the part that is now wrong. Never add a note about the old behavior or why it changed.
- No "previously", no "now", no correction layered on a correction. Git holds the history.
- A section that grew by accretion is rewritten, not appended to.

When code changes, update everything that describes it in the same change.

- The function comment.
- The package `README.md`, if a decision or a limit changed.
- CLI help and user docs, if a flag, output or refusal changed.
- Tests, per the rules below.

## Tests

- A test names behavior that exists now. When behavior changes, delete the tests for the old behavior.
- A removed special case takes its tests with it. A general rule that replaces several cases gets one test.
- A change that removes behavior leaves fewer test lines than it found.
