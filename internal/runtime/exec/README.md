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

## No fakeroot

- A launch never uses `--fakeroot`. Only a `.def` build does.
  - A system change is one more overlay, built from a `.def`. Made in a writable `.img`, it replaces files of the overlays below.
  - Fakeroot runs commands as uid 0, and some tools behave differently as root. RStudio Server opens no session by default.
  - A writable `.img` of the user does not mount with it, unless the user has a subuid range, which an HPC cluster rarely gives. With a range, it leaves folders of root in the `.img`.
  - `exec` and `e` refuse the option, since they pass unknown ones to Apptainer.
- A writable `.img` whose files belong to another user, root included, is refused before the launch. `overlay chown` fixes it.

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
- With no terminal, `exec`, `e` and `run` start the command under `_supervise`, the container's first process.
  - The container closes when its first process ends, and a shell ends on SIGTERM without telling the program it started.
  - It signals the whole process group and waits for it, so a program can save while its files and `env.img` are still mounted.
  - It adopts programs whose parent has gone, since it can only wait for its own children. It must collect each one that ends, or a long session fills with zombies.
  - It has to be inside. A stop sent from the host to the whole group ends the shell too, and the container closes while the program still saves.
  - The command needs a process group of its own for that. At a terminal, Ctrl-C would then not reach it, so it is not used there.
  - A run in the background of a terminal counts as at one, since it may be brought to the foreground.
  - It kills what is left after 25 seconds, and the container gets 30, the default `KillWait` of SLURM.
  - The time between TERM and KILL is a site setting on every scheduler. A shorter one, such as the 10 seconds PBS defaults to, cuts a slow save off.
  - An apptainer started as the first process of a container looks for its files in the wrong place. Under `_supervise` it is not the first.
- The exit code is the command's own after any of these. A script must not go on as if a stopped command had finished.
- A CondaTainer that is killed with SIGKILL cannot stop its container, so the command keeps running. That is accepted: a scheduler ends what is left of a job.
  - Outside a job, the command has to be stopped by hand.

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
