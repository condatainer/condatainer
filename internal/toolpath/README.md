# internal/toolpath

The one place that decides which binary runs for an external host tool. Nothing else resolves a bare tool name.

## Why a separate package

- Three concerns were tangled, and only one is generic.
  - Provisioning the self-provisioned toolchain (`internal/libexec`).
  - Finding a runnable path for a name.
  - Shaping errors from image tools (`internal/image/tool`).
- `internal/conda` needs the lookup and has no use for the image error shape.
- `internal/image` already imports `internal/image/squashfs`. Resolving through anything that leads back to `internal/image` would cycle.
- A separate package is importable from `conda` and from `image` and its children alike.

## Why the preference lives here

- `libexec` answers "do I have this, and where". It has no opinion about `PATH`, the FHS directories or which source wins.
- This package decides.
  - The provisioned copy comes first. It is required, so it wins even over a same-named binary on `PATH`.
  - Then every `PATH` entry.
  - Then the tools bundled with the `host_apptainer`, when one is set, read from `apptainer buildcfg` once per process.
  - Then the FHS directories.
- `ResolveFor` finds a tool as one apptainer would: its own tool directory, then `PATH`, then the FHS directories. It never uses libexec's copy, since a host apptainer does not.
- A host `mksquashfs` or `unsquashfs` below squashfs-tools 4.4 is skipped, with the reason kept for the error. A good copy later in the order can still win.
- Nothing is special-cased. A name libexec does not provide, such as `rsync`, is simply not found there and falls through.

## Cache

- Running host binaries (`apptainer buildcfg`, a tool's version flag) is remembered in a per-user `toolpath.json` in the personal cache directory.
- Each entry records the size and mtime of the binary and is ignored when they differ.
  - An unloaded module, an upgrade, or another node's different binary just misses.
- Only the answer of a binary that ran is stored. A failed run may be about the moment, such as a library whose module is not loaded.
- There is no on-disk cache inside a container, where the same path can name a different binary than on the host.
- Config is not used. A config file can be a group layer read on hosts with different modules.
- The cache is never needed for correctness. Deleting it is harmless.

## Host-side and container-bound

- `Resolve` and `Command` are for a host-side call with no bind mount to build. Examples are freeze's own packing and reading `conda-meta` out of an image.
- A container-bound call needs the tool's containing directory bound in too, so the absolute path resolves inside the container.
  - It bypasses this package and uses `libexec.ApptainerPath`, `libexec.Path` or `libexec.MicromambaPath`.
- `Command` is `Resolve`, `exec.CommandContext` and a debug log. It has no opinion about stdout, stderr or error shape.
  - Callers wrap the result in their own error type, since they need different information.

## fuse2fs that corrupts a writable image

- A `fuse2fs` before 1.47.3 ignores the truncate in `open`, and a file rewritten shorter keeps its old size.
  - libfuse 3 passes that truncate to `open`. libfuse 2 sends it separately, so a `fuse2fs` on libfuse 2 is not affected.
  - The check therefore needs both facts: the version, and whether the binary is linked against libfuse 3.
- The libraries are read from the ELF header, not by running `ldd`, which executes the binary's loader.
- A binary that is not ELF, or whose version cannot be parsed, is never blocked. A wrong refusal costs more than a missed warning.
- The answer is cached per binary.

## Not routed here

- Apptainer is a policy choice between two named candidates, gated by a zstd floor and, for a fakeroot exec, by where it runs. `Resolve` has nothing to offer it.
- Scheduler tools and the proxy tools (`ssh`, `loginctl`) keep their own resolution.
  - libexec does not provide them, so routing them here would only reach the `PATH` and FHS fallback.
