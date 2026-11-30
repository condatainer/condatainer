# internal/runtime/runscript

Reads the header block of a script `run` executes.

- A run script has one model, `Header`, read by one `notation.DecodeHeader`. `run`, `create --needed-by`, the project scan and the dry run all read it, so they cannot disagree about a file.
- It reads `#DESC:`, `#DEP:`, `#SLOT:`, `#BIND:`, `#WRITABLE:` and `#FAKEROOT:`. The `#DEP:`, `#SLOT:` and `#BIND:` line types are `runtime/mount`'s, shared with a helper.
- The resource and job-control headers are passed over, since the scheduler reads them from the same file. So is `#AUTOUPDATE:`, which cnt's updater reads.
- Any other header is refused, naming its line and listing the headers a run script reads, so a typo shows beside the key it meant.
  - A typo or a header a newer client added would otherwise be dropped, and the job would run without it.
  - A note written `#TODO: …`, with no space after `#`, reads as a header. `# TODO: …` is a comment.
- `#DEP:` lines mount in the order written, and a name may repeat: each release mounts at its own prefix, and the later one wins on `PATH`.
- A `#DEP:` name takes `min=` and `max=`. Outside a project it resolves to the newest installed release in range. Missing, `create --needed-by` builds the newest a recipe source or conda lists in range, as a recipe's `#DEP:` resolves.
- Every line is read and every problem returned at once. What did read comes back with the error, so the project scan reports a bad line and still pins the rest.
- It never resolves, binds or starts anything. The caller does, from the `Header`.
