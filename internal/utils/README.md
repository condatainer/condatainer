# internal/utils

## Imports

- `utils` imports no other condatainer package, so any package may import it.
- Parsers of text conventions that many packages share live here: versions and header lines. Durations and memory sizes are in `utils/units`.
- Module names are not here. A name is the identity of an artifact, with rules of its own, so it is `internal/module`.
- A reader that needs a package's own rules stays in that package. Recipes are `build/recipe`'s, build rules are `build`'s.
- A group of parsers with a rule of its own is a subpackage of `utils`, which imports no other condatainer package either.

## Names

- Every name check lives here, so two readers cannot drift apart on one rule.
- `IsName` is the one rule for a name an author declares: an option, a `#PH:` axis and its `{{name}}` token, a `#INPUT:`, a slot, a group, a short name and a helper parameter.
  - A name is kept as written. Nothing changes its case, so no two names can meet as one, and upper case is allowed.
  - It starts with a letter, so a name that becomes a variable, a parameter or `$CNT_BUILD_INPUT_<name>`, is one a shell can read.
- `IsVariableName` is a shell variable an author or a manifest gives: an `#ENV:` name, a slot's `env=`, and an artifact's recorded variables.
- A module name is not here. Its parts, versions and `--` are `internal/module`'s rule.

## Shell text

- A value written into shell text goes through `ShellQuote` or `ShellWord`, so it reaches its program as one word. No package keeps a quoting function of its own.
- A helper's `#BIND:` is the one exception, since variables in it must still expand.
- `ShellWord` leaves a plainly safe value bare, so a generated script stays readable.

## File lock

- `AcquireFileLock` is an `fcntl` lock, not `flock`, because Apptainer uses `fcntl` on a mounted ext3 image.
  - `flock` conflicts with an `fcntl` lock only on filesystems that fold the two together. NFSv3 does, NFSv4 does not.
- A running `.img` is left to Apptainer, which locks it itself. Only `.sqf` and `.sif` are locked here.
- A write lock opens `O_RDWR`, because an exclusive `fcntl` lock needs a writable descriptor. An image with its write bit cleared is therefore protected.
- A shared lock opens `O_RDONLY`, so a protected image can still be read.

## Changing a file

- `UpdateFile` is for a small file that a command reads, changes and writes whole, such as saved logins.
- It locks the file itself, not a lock file beside it. A lock file in an environment overlay would end up in its snapshot.
- It replaces the file instead of writing over it. A crash or a full quota then leaves the old content whole.
- A lock belongs to the inode, and a replace gives the name a new one. The name is therefore checked again after the lock is held.
- The replace is the holder's last step, so whoever locks the new file reads it complete.
- An empty file is a file without content yet. Its readers must accept one.
- The wait is bounded, since the holder may be on another host.
- Several files that change together need one lock file of their own instead.

## Header blocks

- A line after the block is ignored and warned about, never silently dropped. One warning names all of a file's ignored lines.
- Scheduler directives are matched by prefix and handed to the scheduler packages verbatim, since `#SBATCH --time=01:00:00` has colons in its value.
- `StripComments` is what the keys hash. It removes whole-line comments only, since a trailing `#` may belong to shell (`echo "a # b"`, `${v#pre}`). It never touches what is stored or what runs.

## Versions

- `CompareVersions` decides which version is newer everywhere a version is picked: a module's release, and a tool such as Apptainer or fuse2fs. Its cases are in `testdata/versions.json`, which cnt's scripts read too, so the two cannot disagree about the newest version.
  - A leading `v` is ignored, since `v1.2` is `1.2`. Any other letter is part of the version: `r204` is not `204`.
  - A pre-release starts at a dash and a letter, or at `alpha`, `beta`, `dev` or `rc` after a number. A lone letter such as `2.7.11b` or `1.1.1w` is a patch release, above `2.7.11`.
  - `a1` and `b2` are not read as pre-releases, since a lone letter after a number is a patch release.
  - Pre-release words order alphabetically, so `dev` sorts by spelling, not meaning.

## Logout

- `KeepAfterLogout` is for a background process of the user's: the shared proxy and `server start --daemon`.
- The default of `KillUserProcesses` differs by site and by systemd build, so an unreadable setting is never taken as `yes`.
- The value is asked of logind over the system bus with `busctl`, since only logind knows the default it was built with.
- No config file is read. A failed `busctl` is an unreadable setting.
- The per-user lists, `KillOnlyUsers` and `KillExcludeUsers`, are not read. The value is the system's, so a site that sets them may see a wrong warning.
- The setting is claimed in a message only when it was read as `yes`.
- A found `no`, or linger already on, ends the check with no output.
- An unreadable setting still tries `enable-linger`, which does no harm, and a failure says what to ask the site for.
- A site without `loginctl` gets no output.

## Download timers

- `Guard` is the one timer pair for an HTTP request: the input fetch, `DownloadFile` and the catalog index use it.
- The connect timer covers the CONNECT exchange with a proxy and the TLS handshake, which a transport's own timeouts do not.
- The idle timer is for the body. A body that keeps arriving is never cut, so no download has a limit on its total time.
- The wait for the first byte is the transport's `ResponseHeaderTimeout`, set by each caller. A server that builds a file on request is bounded there.
- A timeout error drops the request's own error, since that carries the URL, and a URL can carry a token.
