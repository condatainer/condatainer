# internal/helper/helperscript

Reads the header block of a helper script.

- A helper has one model, `Header`, read by one `notation.DecodeHeader`. `helper run`, the dashboard and the history all read it, so they cannot disagree about a file.
- It reads `#DESC:`, `#PARAM:`, `#ENV_PACKAGE:`, `#ENV_VAR:`, `#ENV_REQUIRED:`, `#SINGLETON:` and `#URL_MODE:`, and embeds `mount.HelperHeader` for `#DEP:`, `#SLOT:` and `#BIND:`, and `jobrequest.Resources` for the job headers.
- A helper's `#DEP:` and `#SLOT:` name overlays, never files. A helper runs wherever it is started, so a path in it would mean a different file each time.
  - A helper's resource line takes no condition. The flags of `helper run` and the dashboard override it, so a choice between lines would decide nothing.
  - No job-control header and no `#WRITABLE:`: the launch decides those.
- `#AUTOUPDATE:` is `autoupdate.UpdateHeader`, embedded as an ignored part: accepted and not read.
- Any other header is warned about and skipped, so a helper written for a newer client still starts on an older one, and its script falls back.
  - An option a header does not take is refused, since a line read without it would mean something else.
- Every line is read and every problem returned at once, so an author fixes a script in one pass.
  - A script for a newer client is the exception. Its description and minimum are still returned, so a list shows it.
- It never resolves, binds, asks or starts anything. The caller does, from the `Header`.

## Parameters

- A parameter's name is what the user types and what config and history keep, in its exact case. cnt writes it in lower case.
- `export=` names the variable the script reads, so the name need not be one: `#PARAM: password export=PASSWORD`. Without it, the variable is the name as written.
- Two parameters exporting one variable are refused, so one variable always has one source.
- The variable is refused when the helper's job already holds it. The owners are named by what can be listed completely: `CNT_*`, the resource variables in `scheduler/jobenv`, the scheduler prefixes, and `apptainer.EnvPrefixes`.
  - A single name a scheduler or the system sets, such as `NCPUS` or `PATH`, is not refused. No list of them is complete.
- `values=` is closed. A parameter is fixed choices or free text, and no helper needs both.
- `desc=` is required, since the form and `helper run --help` show it as the label.

## Variables of the environment

- `#ENV_VAR:` says where a tool of the helper keeps its packages, so they do not land in another overlay. CondaTainer itself knows no language.
- It is a default for the overlay, not a setting of one run. So it is written to the `.env`, and `e` and scripts use the same place.
- It does not require an overlay, and a missing one never stops a start. `#ENV_PACKAGE:` and `#ENV_REQUIRED:` do.

## Packages

- An `#ENV_PACKAGE:` line is a package name, checked by name only, so the user may create the overlay with any version and with more packages.
- Its name takes no version constraint. A `>` or `<` would reach micromamba through a shell. A version is chosen when the overlay is created, by `prompt=` or by the user.
- `min=` and `max=` are the versions the script runs with, such as a flag a release added or removed. They are checked against the version installed, so they are a rule, not a hint.
  - They mean what `#DEP:`'s do: inclusive, and `max=4` admits 4.x. An author learns one range.
  - A bound is a conda version, not a module name's part, since nothing resolves it by family.
