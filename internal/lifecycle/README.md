# lifecycle

Decisions behind the record of a name's releases and the client's own release.

- One record serves config keys and notation names, so the two cannot drift.
- A name is added, deprecated and retired at a release. Each is optional.
- Dates are never used. A retirement is set by version.
- A record checks itself: each release parses, `AddedIn` is no later than `DeprecatedIn`, and `RetiredIn` is later than `DeprecatedIn`.
- A deprecation and its retirement are never one release, so a name always warns before it stops working.
- Message texts stay with each user of the record. A config key and a header word are not worded alike.
- Imports only `utils`, so `settings` can use it.
- `config` holds the client's version and sets `Client` at start, since it depends on the readers and they cannot import it.
  - The version stays in `config`, where a release build sets it with `-X`.

## A file's minimum

- A minimum is digits and dots. A label would have no effect, since the client's own label is dropped.
- A release candidate meets the release it leads to, so a new header can be tried on one.
- A local build below a minimum is told and not stopped, since the source holds the last release while the next is developed.
  - It is not silent: `make build` marks every git checkout as local, a site's own build among them.
- An unset client meets every minimum. A test of a reader alone loads no version.
- A trailing `.0` says nothing when a file's minimum is held against a release, so `1.2` asks for `1.2.0`.
