# Memo: fuse-overlayfs refuses a chdir into a union root that lacks other-x

A `cd` into a fuse-overlayfs union started with `--fusemount` fails with `Operation not permitted` when the union root has no search bit for other. The owner's bits do not count.

This memo holds what was measured and what upstream says.

## Symptom

- The stacked freeze, an image over a snapshot, failed: `cd <stage>/merged: Operation not permitted`, then `pack ...: exit status 1`.
- It failed only under a umask of `027`. Under `022` the same freeze passed.
- `ls`, `stat`, `cat` and `tar -cf` on the union worked. Only `cd` failed.
- The plain pack, which mounts no union, was not affected.

## Cause

- The union root takes its mode from `upperdir`. `MkdirAll(0o755)` under umask `027` makes `0750`.
- fuse-overlayfs 1.18 answers `FUSE_ACCESS` in `ovl_access` with one test: `(mask & mode) == mask`, else `EPERM`.
  - It does not read the caller's uid or gid. Only the low three mode bits can match `X_OK`.
  - The reply is `EPERM`, not `EACCES`, and no syscall happens between the request and the reply.
- Root modes tried, with `cd` as the owner: `0700`, `0750` and `0754` fail. `0751`, `0705` and `0755` pass.
- The failing request is always `ino=1`, the root.
- A directory below the root fails the same way when it is entered with `cd`, and works for `ls`, `cat` and `tar`.
  - Checked for directories from the lower image with modes `0700` and `0750`.
  - Directories made in the writable top layer were not checked.
- Inferred, not stated by upstream:
  - The kernel sends `FUSE_ACCESS` only for `chdir` and `access(2)` when the mount has no `default_permissions`.
  - fuse-overlayfs adds `default_permissions` when it mounts itself, so its handler is rarely reached.
  - Apptainer pre-mounts the `/dev/fuse` descriptor and passes it as `/dev/fd/3`. The job's mounts show no `default_permissions` and no `allow_other` in `/proc/self/mountinfo`.

## What did not change it

- `-o allow_other`, `-o default_permissions`, `-o fakeroot` and `-o noacl` on fuse-overlayfs.
- `squash_to_root` on or off. With it the root shows owner `65534`, without it the owner is the user. `cd` failed in both.
- `squashfuse_ll -o uid=<real> -o gid=<real>` on the snapshot mount.

## Upstream

- Issue `containers/fuse-overlayfs#232`, open since 2020, reports `cd` into a `--fusemount` mount failing with `Operation not permitted`. It has no fix.
- Apptainer adds `-o noacl` to its own fuse-overlayfs mounts, after commits `dd7e124` and `2666df2` about POSIX ACLs. That did not help here.
- 1.18 is the latest release. The unreleased Rust rewrite on `main` answers `access` with `reply.ok()`.

## In the code

- `packStacked` sets `upper/` to `0755` after it makes the stage directories.
- `TestMain` of the package runs every test under umask `027`.

## Tested on

- fuse-overlayfs 1.18 from the libexec bundle, FUSE library 3.18.3.
- Kernel 5.14, RHEL 9 family, inside a container, so a second user namespace with one mapped id.
- Not tested: another kernel, a setuid apptainer, and the unreleased Rust version.

## Reproduction

1. Make `stage/upper` with mode `0750`.
2. Mount fuse2fs of an image, squashfuse_ll of a snapshot, and fuse-overlayfs over both, as three `--fusemount` specs of one apptainer job.
3. In the job, `ls stage/merged` works and `cd stage/merged` fails.
4. Set `stage/upper` to `0751` and repeat. `cd` works.
5. Add `-o debug` to fuse-overlayfs. The log shows `ovl_access(ino=1, mask=1)` followed by `error: -1`.
