# Shared cases

`cases.json` holds how a header block scans, how a declaration splits into words, and how a value list reads.

- The Go tests of this package read it.
- The cnt scripts that still read headers themselves check against the same file, at the release they pin, so the two readers agree.
- A case added to the notation goes here, not into a Go table.
