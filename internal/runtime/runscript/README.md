# internal/runtime/runscript

Reads the header block of a script `run` executes.

- A run script has one model, `Header`, read by one `notation.DecodeHeader`. `run`, `create --needed-by`, the project scan and the dry run all read it, so they cannot disagree about a file.
- It reads `#DESC:`, `#WRITABLE:` and `#FAKEROOT:`, and embeds the parts the other headers belong to: `mount.RunHeader` for `#DEP:`, `#SLOT:` and `#BIND:`, and `jobrequest`'s `RunResources` and `Control` for the job headers.
  - A bad job header is refused here, with the script's other problems, before the scheduler compares the headers with the native directives.
  - A resource line's condition is checked against the slots and groups declared in the same file.
- `#AUTOUPDATE:` is `autoupdate.UpdateHeader`, embedded as an ignored part: accepted and not read.
- Any other header is refused, naming its line and listing the headers a run script reads, so a typo shows beside the key it meant.
  - A typo or a header a newer client added would otherwise be dropped, and the job would run without it.
  - A note written `#TODO: …`, with no space after `#`, reads as a header. `# TODO: …` is a comment.
- `#DEP:` lines mount in the order written, and a name may repeat: each release mounts at its own prefix, and the later one wins on `PATH`.
- A `#DEP:` name takes `min=` and `max=`. Outside a project it resolves to the newest installed release in range. Missing, `create --needed-by` builds the newest a source or conda lists in range, as a recipe's `#DEP:` resolves.
- `create --needed-by` refuses only a problem of `#DEP:` or `#SLOT:`, which say what it installs. A bad resource or bind header is left for `run`, so it never stops a dependency from being installed.
  - The whole header is still read, by the same model, so each kind of file still has one reader.
- Every line is read and every problem returned at once. What did read comes back with the error, so the project scan reports a bad line and still pins the rest.
- It never resolves, binds or starts anything. The caller does, from the `Header`.
