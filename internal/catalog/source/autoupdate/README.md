# internal/catalog/source/autoupdate

The `#AUTOUPDATE:` header, and how its `regex=` and a `docker` query are read.

## Decisions

- The header is declared here once. The recipe, run script and helper readers embed it as an ignored part.
  - So building or running a file never depends on how its `#AUTOUPDATE:` lines are written.
  - An older client accepts a line that uses a newer source or option, and no line raises `#MIN_VERSION:`.
- It imports only `notation`, so every reader can import it without a cycle.
- A named `regex=` such as `@version` matches a whole name, so a suffix such as `-rc1` is left out.
