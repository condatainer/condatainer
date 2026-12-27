# internal/runtime/exec

Ephemeral container execution: the container setup pipeline plus Apptainer.

## Root

- The root is `Setup`'s `Root` when the requested overlays name one, else the caller's `BaseImage`, else the configured default.
- The root is required. There is no overlay-only execution, so a container with no root cannot start.
  - `Prepare` fails instead of letting Apptainer report a missing file.
- It must exist. That is the only check. No manifest type is read before accepting something as root.
- Building a missing default root is the caller's job. This package runs images. `internal/build` knows how to make them.

## Apptainer binary

- There is no `ApptainerBin` field. The caller cannot choose the binary.
- It is decided from the final `Fakeroot` value, which is why it is resolved after the root and fakeroot are settled.
- Fakeroot is enabled automatically for a writable `.img` whose files belong to root.
- A writable `.img` whose files belong to another user is refused before the launch.
  - Fakeroot runs commands as uid 0, and some tools behave differently as root. It writes files of another uid only where the user has a subuid range, which an HPC cluster rarely gives.

## Locks

- Shared locks are held on every `.sqf` overlay and the base image while the container runs.
  - That stops a concurrent `remove` or `build --update` from deleting a file in use. Moving it into the store is allowed, since the mount follows the inode.
  - They are taken while Apptainer starts, since both wait on the file system. The start of the container is not covered.
  - A lock that fails stops the container, and its error is the one reported.
  - They are taken one after the other. An NFS server can answer lock requests one at a time, so taking them together gains nothing.
- `.img` overlays are skipped. Apptainer locks them itself, and ours would conflict.

## Signals

- `exec`, `e` and `run` leave an interrupt typed at the terminal to the command. The terminal sends it to the whole foreground group, so the command has it already.
  - Python and R return to their prompt on it. Stopping the container would end the session.
- An interrupt that did not come from the terminal stops the container, since it may have reached CondaTainer alone.
- A termination signal always stops the container, as a scheduler sends it at the end of the walltime.
- The exit code is the command's own after any of these. A script must not go on as if a stopped command had finished.

## Logs

- The debug line of a launch lists variable names, never values. A value can be a credential.

## Proxy and activation

- A job's proxy reaches the container through the host environment, which apptainer passes on. `proxy.ApplyJobEnv` sets it in the process.
  - Nothing here injects it, so a proxy the user set is not replaced.
- An overlay's own `etc/conda/activate.d` scripts are sourced by rewriting the command as `bash -c <activation + exec "$@">`.
  - A static `--env` list cannot express it. It is shell script, not values.

## Host relay

- A launch that sets `HostRun` may get the host-run relay. `internal/runtime/hostrun` decides from the kind and `host_run.launch`.
- The relay's directory is bound at `/.condatainer/host`, beside the executable's `/.condatainer/bin`, so the root of the container gains one entry.
- The relay opens last in `Prepare`, once nothing after it can fail and leave it running. `Close` stops it.
- A relay that cannot open is a warning. The container starts without it.
- A launch inside a container opens none and removes the inherited bind and `CNT_HOST_RUN_SOCK`.
  - The outer apptainer exports its binds to the environment, and a nested apptainer would take the relay from there.
- Kinds: a helper's wrapper names `helper` through a hidden `exec` option, a typed `exec` or `e` is `exec`, and the container of a `run` script is `run`. Builds set none.
