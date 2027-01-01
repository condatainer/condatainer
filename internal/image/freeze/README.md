# internal/image/freeze

## No container

- Freeze and unfreeze run on the host with `mksquashfs`, `mke2fs`, `debugfs` and `unsquashfs`. No base image.
- Reading an image without mounting it needs nothing more.
- `Unfreeze` needs a live mount, because `mke2fs -d` finds whiteout device nodes through `stat()`. An unprivileged `unsquashfs -d` cannot create them at all.
- Packing an image in place needs a mount too.
- Every mount is `MountedRun`, which runs them in one apptainer job.

## The apptainer job

- A bare unprivileged FUSE mount can be refused, because `fusermount3` normally escalates through a setuid-root binary.
  - That path is unavailable on a `nosuid` filesystem, or where the binary is not setuid, or where an admin disabled it.
- `unshare` is not used. Where AppArmor restricts unprivileged user namespaces, a program with no profile is refused one, and `unshare` has none.
  - An apptainer has a profile: the Apptainer package installs its own, and an administrator adds one for the libexec apptainer.
  - So a site allows one program, not several.
- A job has no mount capability. A FUSE server started from its script fails, so every mount is declared up front, in order, and the script only reads them.
  - Apptainer makes the mounts itself, in the namespace it creates. The user maps to the user, with no root map.
  - A later mount can name an earlier mountpoint, which is how the union layers the snapshot and the image.
- The mounts are `--fusemount`, never `--overlay`. An overlay merges the artifact into `/`, so the root's own files would be read with it.
- The root is a bare sandbox directory made for the job. The host's system directories, the toolchain, the directories on `PATH` and the paths the caller names are bound into it.
  - A file is bound as its directory. A path that does not exist yet stands for its parent.
  - Links are resolved before the job is made, since the folder a link leads to is not bound. The script has the paths too, so resolving only the binds is not enough.
  - `/etc/passwd` and `/etc/group` are the exception and are bound as files. Binding `/etc` brings in the host's `resolv.conf`, which can be a link into `/run`, and the job's root has none.
- `TMPDIR` in the job is the job's own directory. The host's value can name a directory that is not bound, as a scheduler's often does.
- A `--fusemount` specification is split on spaces and commas, and quoting does not help.
  - A path with either is reached through a link in the job's directory.
  - A bind cannot carry a comma or a colon, so a path with one is refused.
- Inside a container the job runs through the libexec apptainer that every container binds, never the host's.
- Apptainer's warnings are dropped, since the root is a bare directory and it complains about what it lacks. Errors still print.
- `fuse2fs` starts through a script that drops its stdout. The pack clears the image's write bit itself, so the write-protected notice would blame the user's file.
  - It shares stdout with the progress bar of `mksquashfs`, so the notice cannot be filtered from the job's output.
- The mounts end with the job. Nothing is unmounted with `umount` or `fusermount`, so a killed run leaks no mount.
- A write-protected `.img` mounts read-only on its own. The job holds no capability that skips permission checks, so `fuse2fs` decides by the mode bits.

## Reading files in the job

- Without a root map, a file owned by another uid shows as the overflow uid.
  - `fuse2fs` checks permissions as the user, so it refuses a file whose owner is another uid and whose mode excludes the rest. The image is mounted with `-o fakeroot` to check as root, when its `fuse2fs` has the option.
  - The other mounts read every file already: `squashfuse` and `fuse-overlayfs` do not enforce the mode bits for the user who mounted them.
- `mksquashfs` packs a file it cannot read as an empty one, or leaves it out, and exits 0. The pack script reads its messages and fails on either.
- `debugfs` exits 0 on a damaged folder and lists nothing. A freeze stops on what it prints, since a bare freeze removes the `.img` afterwards.
- The archive is packed `-all-root`, so the owner it records does not change.
- `mksquashfs` sizes its cache from the host's memory, not the job's. A freeze gives it the limits a build does.

## The job's command

- The job starts through the hidden `_mount_job`, a process that never enters a namespace.
- `Pdeathsig` would let the kernel tell a process its parent died, but the apptainer drops it when it enters its namespace.
  - Killing only the parent of a plain launch leaves the FUSE servers and the work running.
  - `_mount_job` keeps its own `Pdeathsig`, and stops the apptainer on it. That ends the FUSE servers and the work.
- Cancelling kills the command's process group, which takes the apptainer with it.
- The leak window is narrowed, not closed. Killing `_mount_job` directly still orphans the job.
  - What has to die is a tiny short-lived process, not condatainer for the whole mount.

## Unfreeze ownership

- The job maps the user to the user, so a file shows as the overflow uid unless the FUSE server is told another.
- `squashfuse_ll` is mounted with the owner's uid and gid, so `mke2fs -d` records them and no pass over the image follows.
  - The whiteout nodes take the owner too.
- An owner other than the caller's is applied after the build with `ext3.ChownRecursively`, which `overlay chown` also uses.

## The `.env`

- A `.env` that sets `PATH` is refused before anything is read, since a frozen overlay could never apply it.
- A line that is not `NAME=value` or a comment is refused, as is one whose name or quoting cannot be read. A bare freeze removes the `.env`, so a skipped line would be lost.
- A mount skips such a line, since it has nothing to lose.
- An `unset NAME` line drops the name from the snapshot's variables as the artifact is made. The artifact records no unset, so nothing about it changes the key or the compare read.
- An unset with nothing to remove is fine and says nothing. It also declines a variable a helper would add, and a rebuilt snapshot does not break the `.env`.
- An `.img` with no files still freezes over a snapshot when its `.env` sets or unsets a variable, since that change is what the freeze carries. With nothing in either it is refused as an empty overlay.

## The artifact's mode

- It gets the group sharing a build's does. A teammate cannot replace a snapshot they cannot write, since that reads as write-protected.

## Freezing over a snapshot

- A thin `.img` holds only what changed since the snapshot beneath it. Freezing it alone would drop the snapshot's content.
- So a freeze packs the two layered, and the artifact is self-contained.
  - It holds the snapshot's files, the `.img`'s edits over them, and both sets of deletions.
  - It is the same whether the artifact replaces the snapshot or goes to an explicit destination.
- Both are mounted read-only as lower layers of a `fuse-overlayfs` union, with a scratch upper. Neither is written.
  - The union applies edits, deletions, opaque directories, type changes and symlinks exactly as a mount does, so none is reimplemented.
- The union reports every file as owned by root, with `squash_to_root`. The archive is packed `-all-root`, so the recorded owner is the same.
- The union swallows every char `0:0` node, in any layer. Whiteouts are injected as pseudo-files instead.
  - The `.img`'s own, including the char `0:0` nodes it holds.
  - The snapshot's, read from its archive listing. Its whiteouts hide base files, and dropping them would bring those back.
  - A snapshot whiteout is skipped when the `.img` recreates the path, or hides a directory above it. A pseudo-file cannot sit under a missing directory.
- The union does not see a folder the kernel's overlayfs marked as replaced, since a `trusted.*` attribute is hidden from it. What the snapshot holds there is excluded from the pack.
- A deletion stays a whiteout even where nothing beneath it needs one, since the base may hold the same path.
  - Inside `/cnt_env` it does not, since no base has that folder. The kernel's overlay lists the name of a whiteout when only one layer has the folder, and pip and micromamba read those names.
- A file is excluded by pattern. An exclude by path takes every hard link of the file, and the kernel's overlay hard-links its whiteouts.
- The snapshot's own `.cnt` metadata is not carried. The new archive gets its own.
- Its variables are carried, with the `.env`'s over them. A new `.img` has no `.env` that holds them.
  - They are written as `NAME=value` lines, a value quoted only when it holds `##`, has a blank at an end or starts with a quote. A read gives every value back.
- Its description is kept unless `-d` or the `.env`'s `#DESC:` gives one, for the same reason.
- The manifest records `fuse-overlayfs`'s version with the other tools, since it decides the merged content.
- The extra FUSE processes run in the same namespace as the mount, and are killed when the pack ends. Otherwise the namespace would never end.

