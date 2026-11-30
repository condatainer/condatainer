# Shared cases

`versions.json` holds how two versions order, grouped by the rule each case pins.

- `TestCompareVersions` reads it.
- The cnt scripts that order versions check themselves against the same file, at the release they pin, so the two agree on which version is newest.
- A case added to the version order goes here, not into a Go table.
