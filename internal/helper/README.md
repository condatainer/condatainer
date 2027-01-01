# internal/helper

Runs the lifecycle of a helper service job: resolve params, check overlays, submit, watch, stop.

## Submitting

- Headless or scheduler is chosen automatically, and `RunOptions.NoSubmit` forces headless for one run.
- `NoSubmit` is per run because the server is one long-lived process serving concurrent requests. Global config cannot be flipped for one caller.
- A failed submit never falls back to headless. Running a compute-node job on a shared login node needs consent.
- Every run records `Runner`: `local`, or the scheduler type (`SLURM`, `PBS`, `LSF` or `HTCondor`).
  - `JobID` and the early status only say which path it took until the run is `running`. After that nothing else does.
- Every run records `Connect`, the `helper.connect` value at submission.
  - The bind address is fixed at submission. Only `direct` binds all interfaces.
  - The dashboard that connects later may be a restarted process, so it reads the run, not current config.
- Every run records `URLMode`, how its link reaches the app: `subdomain`, `strip` or `base`.
  - It is the mode the script declares with `#URL_MODE:`, as `server.helper_url` allows. The key is read once, at submit.
  - `path` refuses a helper that declares no path mode. `subdomain` ignores the declaration and passes no prefix.
  - A path run gets `CNT_HELPER_BASE_PATH`, `/h/{id}`. A script works with it unset, since an older client sets none.
  - The browser's landing URL plays no part. A path link is relative, so it holds on any host.
- `server.site_url` says that the site has a dashboard. Nothing on a login node can show it: the worker's socket is on the web host, and an idle worker exits.
  - A run the site can open starts no server of the user's own, and has the link of the site.
  - A run with no path mode, or with no job, cannot be opened there and still starts one.
  - A server that already runs on this node wins, since the user started it.
- Headers are read by `helperscript`, one decode of the whole block. A line that does not read refuses the run and names its line.
- Account and partition resolve the same way on every entry point: flag or dashboard field, then config.
  - A rerun from history fills them as a typed flag does, so they win over the saved config.
  - A scheduler run records them in its history. A headless run ignores them, so it records neither.
  - They are applied once, in `buildHelperScriptSpecs`.
  - There is no script-header tier. `#NCPU:` and `#MEM:` describe what the workload needs. Account and partition describe the user's own cluster access, which a script cannot know.

## Starting from the CLI

- `condatainer helper run` resolves every value, prints one table and asks `Start? [Y/n]` once. The dashboard is the interactive path.
  - A menu that depends on what runs or what the history holds is hard to predict, to script and to test.
- `-y` starts without the question. With no terminal and no `-y`, `run` refuses, so a script never starts what it did not mean to.
- A value resolves in this order: a flag, the run named by `--rerun`, the helper's saved config, the script header, then the config.
  - Account and partition have no script tier. They come from the flag, the saved config, then the config.
- `--rerun` applies the run to empty options first and lays the flags over it, so a flag beside it wins.
  - A rerun is a new run with a new id. The run it came from stays as it was.
  - A number counts the helper's finished runs, newest first, over the whole kept history. It moves when another run finishes.
  - A run id names one run for good, so a script uses it.
- A refusal names what is missing and prints no command, since the right command depends on what the user meant.
- Every problem found comes back with the plan, so one table shows them all. A missing env is found beside missing values.

## Check order

- Slots and parameters with no value are found before any overlay is looked for.
- The env check runs before any overlay is looked for.
- `PlanRun` returns the plan resolved so far beside its error. The table is drawn from it.

## Saved config

- A key is a run setting (`cpu`, `mem`, `time`, `gpu`, `account`, `partition`), `slot.NAME` or `param.NAME`, as the flags are `--cpu`, `--slot` and `--param`.
  - The prefixes keep a slot, a parameter and a run setting apart, so `#PARAM: cpu` never meets the saved `cpu`.
  - A key is kept and matched in its exact case, as every name is. Any other key, or a slot or parameter the helper does not declare, is refused, so a mistyped key is never saved.
  - A parameter's value is checked against its `values=`.
- It stands below `--slot`, the form and a reused run, since those are choices made for this run.
- When it is saved, a closed `choices=` takes a choice as written, by its full or short name.
  - A partial name is refused there: what it resolves to depends on what is installed when the helper runs.
- When the helper runs, it is checked as a `--slot` value is. One the slot no longer takes is refused, not dropped, since the user saved it on purpose.
- A saved slot is checked against the line of the current distro.
  - The dashboard saves every field at once, so it does not check a value that has not changed. A value for another distro does not stop the other settings being saved.
- A helper job saves a default with `condatainer _helper config-set`, since the public `helper` commands refuse to run inside a job. A value saved on a first run, such as a computed tunnel name, is passed in on the next.

## Source index

- An HTTP source lists its helpers in `index/helpers.json.gz`, the only copy a client reads. A directory source has no index, and its helpers are read from their files.
- Each entry carries `sha256` of the script bytes. A client then tells whether an added copy is current without downloading it.
- An entry with no `sha256` makes that source's helper index unreadable. A half-read index would report every helper as changed.
- `description` is optional. A script with no `#DESC:` is searched by name only.
- `min_version` is the script's `#MIN_VERSION:`, so a list or a preview marks a script this client cannot read without downloading it.
  - A directory source has no index, so it is read from the file.

## Added helpers

- A hidden `.installed.json` in each helper-scripts directory records what `add` put there: the source and the hash of the file as added.
  - A script with no entry is the user's own. An entry whose file is gone is ignored.
  - `schema_version` is required and matched exactly. A newer one says to update CondaTainer.
  - A change rewrites the file under a lock, so the CLI and the dashboard changing it at once keep both entries. The lock wait is bounded, since the holder may be on another host.
- `add` refuses a name already added and a file it did not install, and `--force` replaces either and records it. A hand-copied file equal to the source's copy is only recorded.
- `--force` is on `add` only. It is the one place a local edit is overwritten, and it is given per name.
- A download must match the index hash. A mismatch means the index is stale, and nothing is written.
- A download is written only when its header reads, so an add or an upgrade never installs a script that cannot start.
- `upgrade` replaces a helper in the directory where it was added, and keeps and reports an edited file, a dropped one, one whose new copy needs a newer client, and one in a directory the user cannot write.
- `remove` deletes only what `add` recorded, and lists it and asks first.
- One name failing never stops the rest. The errors are joined.
- A copy hidden by a nearer directory is noted by `add` and `upgrade`. `remove` names the copy it uncovers.

## Script copy

- A run executes a copy of the script in its state dir, made at submission. Changing the helper-scripts directory then cannot interrupt a run.
- The first line must be an allowed interpreter line, and the run executes that interpreter on the copy.

## State files

- The state dir is made on the login node, with `events` and `job.log` created empty in it.
  - A file the job creates on a compute node stays unseen on the login node for the NFS lookup cache time, about 30 seconds.
  - The run would stay `pending` and its tunnel closed for that time.
- The state dir is `0700`. The events, the job script and the log can hold a token or a password, and a helper may write more files there.
  - The mode of the folder covers a file whatever its own mode is.
  - `events` is `0600` as well, since it always holds the token of a link.

## Binds

- The job script fills in a `#BIND:` line and passes it to `exec --bind`. `exec` needs no flag of its own for helpers.
- A `#BIND:` value reaches the wrapper's shell as one word. Only `$VAR` and `${VAR}` in it expand, on the node the job runs on.
- A space or a quote in it, or in a parameter's value, is text and never runs. So is a command substitution in a parameter's value.
- An unset or empty variable fails the launch, and the job log names it.
- Filling in with the shell differs from a run script in what is caught:
  - A shell variable that is not exported, such as `UID`, expands.
  - A value holding `,` is not caught, since `--bind` separates binds there.
  - A value holding `:` is refused only when the result is no bind.
- `exec --bind` reads its value as CSV, so a host path holding `"` fails the launch.
- The job script creates a host path under `$CNT_HELPER_STATE_DIR/` or `$CNT_HELPER_TMPDIR/`. Any other missing one stops the launch.
- Nothing is created before submission, since the temp directory is usually local to the compute node.

## Environment changes

- A change to the `env.img` runs in the helper's job, so an install never loads the host that launches.
- History leaves the change out, so a rerun starts on the overlay as it is.
- A scheduler can run a job again, so every step of a change can run twice.
- Each overlay is its own `create`, so the job card can say which one is installing.
- A package the change names counts as installed when the launch is checked. Its version is not.
- A launch is refused when a queued or running helper has the same `env.img`, since the job could not open it.

## Overlays

- The `#DEP:` and `#SLOT:` lines are the overlays to load, one per line, in the order written. Required, optional and slot lines are mixed as written, and the last of a type is topmost and wins file conflicts.
  - Types are layered first (`os`, then `app` and `data`, then the env snapshot, then the writable `.img`), so the written order decides only among overlays of one type.
  - It matters between two `os` overlays: `dpkg` reads the status file of the topmost, so an `r` slot is written before `r-build-essential` to leave the packages that one installed visible.
- Standing in a project, a name resolves as `exec -o` does, and a helper never adds a pin.
- A name nothing installed answers is built as it is outside a project.
- The job installs what is missing, so a login node or a web server builds nothing.
  - A data overlay, a build that runs as a job and one that asks for input refuse the launch, with the command to run first. A data overlay is slow even to download.
  - No job chain builds them for the helper.
  - The job's installs wait for another run that makes the same overlay.
  - A slot's variables and commands are not checked for an overlay the job installs.
- A pinned overlay or `env.sqf` that is not on this machine is restored by the job, with what it depends on and the project's root.
  - The packages of an `env.img` over a missing `env.sqf` cannot be read, so they are not checked.
  - No version is picked again and the lock is not changed.
  - One `project restore` supplies them all.
  - A changed file, and a pin no restore can supply, stop the launch.
- A named overlay is a fixed requirement. It is installed without a prompt.
- A line with `min=` or `max=` takes the newest installed release in its range. Missing, the newest release a source offers in range is installed, as `create --needed-by` picks one, a bare name under the distro.
- A line with `type=` takes only an overlay of that type, and a missing one is built from a recipe of that type.
  - The `create` it starts runs at the launch's directory and carries `--no-project`, or it could expand a name under another distro than the one that looked for it.
- An `optional=true` line is mounted when an installed overlay satisfies it, and skipped otherwise.
  - It never builds or pulls one the project does not pin unless the launch names it, so a site decides what a helper offers by what it installs.
  - It resolves like a required name, including through a project's pins.
- A `#SLOT:` is bound with `--slot SLOT=OVERLAY`, and its overlay mounts where its line is written among the `#DEP:` lines.
  - A slot with no default and no value refuses the launch.
  - A closed list completes a value against its choices, a pinned choice first, so only a choice is ever built.
  - A missing overlay is built like a required name, then checked for the variables and commands the slot needs.
  - An optional slot is never built, as an optional line is not. One whose overlay is not installed is skipped.
- Names resolve against what is installed before anything is built, so a satisfied name costs no network call.
- A `-o` overlay is the user's own, so it is never built or restored.
  - It is checked before anything is acquired, as `exec -o` reads it where the job runs. A job would fail on a missing one only after its queue wait.
- `#ENV_PACKAGE:` is two requirements: the packages are installed, and a writable form exists to install into. `#ENV_REQUIRED:` is the second alone.
  - A bare `.sqf` snapshot can satisfy the first. It cannot satisfy the second, so the plan refuses it and guided creation runs.
  - Guided creation still mounts the paired snapshot during the install. Only the difference lands in the new `.img`.
- `#ENV_VAR:` is added to the `.env` of the writable overlay at every start that finds it missing, after a create and before the helper.
  - It is not a choice, so packages stay in a place of their own in the overlay whichever way the overlay was made.
  - A variable that the `.env` or the paired snapshot sets or unsets is never changed. An `unset` line is how a user declines one.
  - A `.env` that cannot be written does not stop the helper.
- A package is checked by name, and its version only against `min=` and `max=`.
  - A range reaches micromamba only as an exact version, the newest listed in range, since a `>` in a spec is read by the shell.
- The package check reads the `.img` and its paired snapshot together.
  - A thin `.img` on a frozen snapshot holds only the newest delta. Checking it alone would block every helper on a good environment.
- `CheckEnv` reports size and snapshot through the paired lookups for the same reason.
- A pinned `env.sqf` that is missing still counts as the folder's environment, so the launch restores or refuses it instead of starting without it.
- The pin is checked before guided creation, which would otherwise build on a snapshot the project does not accept.

## Stopping

- A stop is a SIGTERM to the wrapper. The scheduler's cancel signals only the batch shell, and headless runs signal the process group.
  - A headless process is signalled only when its command line names the run, since a process id is used again.
  - A run with no lock record is refused for its first minute, since a network disk shows a new file late. After that its wrapper is taken as gone.
  - A failed SLURM cancel is a stop only when the job is gone by `squeue`. If the controller does not answer, the run stays active and ends at its real end time.
- The wrapper runs each command in the background and `wait`s, since bash defers a trap while a foreground command runs.
- Its trap forwards TERM to the command and keeps waiting, so images are unmounted before `done` is recorded (exit code 130).
- Only 130 and 143 count as a stop. Another code above 128 is a failure: 137 is often a memory limit, and Apptainer gives 255 for a container it cannot start.
- A run that ends with no exit code recorded is a failure, since its wrapper was killed. It is `done` when it never left the queue, its time was up or the user stopped it.
- `--stop-grace` is `stopGraceSecs`, kept inside the scheduler's TERM-to-KILL delay.
  - Killing a writable image's `fuse2fs` mount leaves the image needing recovery.
  - Nothing in the wrapper kills the container before that delay expires.
- Before the container is launched, an earlier trap records `done` and cleans up directly.
- The forwarding trap is armed just before the first command. A stop that lands before a command has a pid is forwarded once it has one.

## Waiting

- `condatainer helper run <name>` returns once the job is submitted.
- With `--wait`, the command waits until the service is ready or the job ends. Ctrl+C there detaches and never stops the helper.
- No background process watches a run. The dashboard server records `start`, `ready` and `done`, and `helper status` reads a run's events when none were recorded.

- A run's walltime counts from its `start` event. A job can wait in the queue longer than its walltime, so a pending run never expires by time.
  - It is closed when the scheduler no longer has its job. The scheduler is asked once the run is older than its walltime, or by the dashboard while it is open.

## A job that runs again

- A scheduler can requeue a helper's job, which then runs the helper once more on another node and port.
- A `start` event begins a new run, so only the events after the last one count. LSF does not report how often a job started.
- A `done` event with `stopped` says that a signal ended the run. The job may run again, and only the scheduler knows.
  - In the queue: the run is pending. Still on a node: it is ending, and is asked about again. Over: it is done.
  - With no answer the run stays as it is. With no scheduler to ask it is closed.
  - A headless run never writes it, since nothing starts it again.
- A run past its walltime is asked about as well, since its job may be back in the queue.
- A run that was closed is active again when its job starts later. The events of closed runs are read only when written to after the end.
- `last_start` in the record of a pending run marks the events of the run before, which must not be applied again.
  - It is compared with the start event's own time, so the clock of the login node does not matter.

## State files

- The compute node appends `start`, `ready`, `done` and message events to one `events` file, and the job's output goes to `job.log`. The login node reads them.
- They sit on shared storage because the two never share a host.
- `_helper ready` waits for the port to accept connections before writing `ready`, so `ready` means listening.
  - The wait has a timeout so a service that never binds cannot hang the script. It reports ready with a warning.
  - Port `0` with an external URL needs no local port and no tunnel.
- `_helper ready` and `_helper gate` also read the link's path from `CNT_HELPER_URL_PATH`.
  - A link can hold a token, and `ready` waits up to a minute with its arguments visible to every user of the node.
- `_helper gate` is for an app that has no token login of its own. The app listens on a Unix socket.
  - The gate starts the app, since only a parent gets an exit code. A crash after `ready` is then recorded as a failure.
  - The dashboard goes to the socket. The gate opens a port only when the dashboard asks, since a port is open to every user of the node.
  - `helper.connect=direct` needs a port, so the gate opens it from the start.
  - The dashboard asks through a file the gate makes before `ready`. A network filesystem can go on reporting a new file as missing.
  - The port the run was given may be taken by the time it is asked for. The dashboard sends the token only to the port the gate reports.
  - Every user of a node can reach a port on its `127.0.0.1`. Only the user can reach a socket in `CNT_HELPER_TMPDIR`.
  - One command makes the token and writes `ready`, so the script never holds the token and it is in no process arguments.
  - The token travels in a header that the dashboard adds, not in the link, so the browser never has it.
  - The gate keeps `Host` and `Origin`, since an app compares them on a WebSocket.
  - The gate chooses the socket for `{socket}`, so the path the app gets and the path the gate waits on cannot differ.
  - A Unix socket address holds a path of 107 bytes, so a longer one is refused.
- A headless wrapper exports the spec's resource variables, so `NCPU` and the rest are set as in a scheduler job.
  - They are the request. No scheduler enforces them.
- The job script calls condatainer by its full path. A job's `PATH` comes from whatever started the launch, such as a service, and may lack condatainer or hold another version.
- `start` is written before anything else runs, so a job that fails during setup still records where it ran.
  - It carries the scheduler's own node name, the one a user can paste into `scheduler.exclude_nodes`.
  - It sets the run's node and moves `pending` to `starting`. `ready` keeps that node.
  - A tunnel dials the node of `ready`. The scheduler's name need not resolve from the login node.
  - The server applies a `start`, `ready` or `done` written while it was down when it starts.
- Views show a node name up to its first dot, and an IPv4 address whole. History and the API carry the full name.
- `StateDir` trusts `CNT_HELPER_STATE_DIR` inside a run, so path resolution inside the container cannot send messages elsewhere.

## Headless liveness

- A headless wrapper has no scheduler to ask.
- Several login nodes can share one state directory, so a pid means nothing off its own host.
- The wrapper starts `_helper hold`, which takes an `fcntl` lock on `{state dir}/lock` and records the owner.
  - Locks are visible from every host, and the kernel drops one when its holder dies, however it dies.
  - The holder ignores TERM, so a stop's group signal cannot release the lock before `done` is recorded.
- `HeadlessLiveness` has three answers.
  - Contended: alive.
  - Free with an owner recorded: gone.
  - Free and never written, or no file: unknown. It claims nothing, and `done`, ready and walltime remain the backstops.
- `KillHeadlessProcess` signals only on the recorded host. Elsewhere it returns `ErrOtherHost`, and neither stop path closes out a run it could not signal.

## Run records

- `helper-history.jsonl` is created `0600` and never shared with the group, even in a group-writable directory, since a run records the parameters it was given, such as a password.
  - An append takes the same lock as a rewrite. A rewrite replaces the file, so a record added beside it would be lost.
  - Every rewrite goes through a new temporary file, so a history written with wider bits is tightened on its next rewrite.
- `helper-history.jsonl` and each run's `events` file are read by any build, including one older than the writer.
- A field is added, never retyped or given a new meaning.
- A reader ignores a field it does not know.
- A line that fails to decode is skipped, so a retyped field would hide a running helper.
- Neither file carries a version.
- Every duration is whole seconds, in `walltime_secs`.
- History keeps the `helper.history_limit` finished runs that ended last. `0` keeps all.
  - A run that finishes prunes the file, and removes the state folder of each run it drops.
  - A pending, starting or running run is never pruned and never counts.
  - Runs are ranked by end time, not by file order, since a long run ends after runs that started later.
- `no_project` is set when the run ignored the project. A rerun ignores it again, since the overlays it recorded were solved without the project.
- `params` holds the values given, by `--param`, the form, the saved config or a reused run, and leaves out one equal to its default, so a changed `default=` reaches a rerun.
  - A reuse drops a parameter the helper no longer declares, or a value no longer in its `values=`, and that parameter takes its default.
- `slots` maps each bound slot to the exact overlay name it mounted. A reuse restores the slots the script still declares, and drops one it no longer declares or a strict slot no longer takes. The exact name keeps a newer overlay from changing what a reused run mounts.

## Shared history

- It records which overlay combinations a project's helpers ran with, so the next person does not rediscover them.
- It lives in the project's `cnt-lock/.helper-history/`, one file per combination.
- A launch with `--no-project` records nothing here. The project did not solve it, so it is not a combination the project's users should be offered.
- It is used only inside an existing project. It never runs `project init` to make a place for itself.
  - A project's presence already changes overlay resolution, so creating one could break the launch.
- Dedup is by content and recency is the file mtime. A repeat bumps the mtime.
  - The bump uses `UTIME_NOW`, not `os.Chtimes`, so any member of a group-writable `cnt-lock/` can do it.
- What is offered back is what the user chose: the `-o` overlays and the slots.
  - A slot is stored as the exact overlay it mounted, so a reuse mounts the same one. A slot the helper no longer declares, or a strict slot no longer takes, is not offered.
  - No parameter is stored. The history is the project's, shared and maybe committed, and a parameter changes nothing that is mounted.
  - A required `#DEP:` is recorded as declared, so a bare name still follows the latest.
- A run with no added overlays and no slot has nothing to offer, so it is skipped.
- Records that differ only in what is not offered are offered once. They stay apart on disk, since the project's signals read the required overlays.
- Reuse is offered, never applied silently. The CLI offers the newest on a fresh start. The web UI has an "Overlay history" button, enabled only when there is something to reuse, that opens a list to choose from.
- The same records feed the project's "used but not pinned" signals, slot overlays included.
- It is a separate package, `internal/helper/helperhistory`, because `internal/project` reads it and `internal/helper` already imports `internal/project`.
