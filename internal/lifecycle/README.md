# lifecycle

Decisions behind the record of a name's releases.

- One record serves config keys and notation names, so the two cannot drift.
- A name is added, deprecated and retired at a release. Each is optional.
- Dates are never used. A retirement is set by version.
- A record checks itself: each release parses, `AddedIn` is no later than `DeprecatedIn`, and `RetiredIn` is later than `DeprecatedIn`.
- A deprecation and its retirement are never one release, so a name always warns before it stops working.
- Message texts stay with each user of the record. A config key and a header word are not worded alike.
- Imports only `utils`, so `settings` can use it.
