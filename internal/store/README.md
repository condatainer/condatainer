# internal/store

Immutable overflow below each images root. A flat overlay keeps the only bare-name slot. A store entry is addressed by artifact name plus a verified complete identity.

## Placement

- An exact flat or stored artifact is adopted first.
- Otherwise a free bare name is taken as flat, and the store is used only when some readable root holds that name at a different identity.
  - A flat artifact answers to `exec -o`, to `list` and to every other project.
  - Taking a free name keeps one identity from being rebuilt once per project.
- `store/` is not created unless a conflict sends something there.
- Occupancy is judged across every readable root, not the destination alone.
  - Reads are nearest-first and writes furthest-first, so a nearer flat copy would shadow a new install and leave two identities on one name.
  - The decision is re-checked under the target's producer lock. A writer that loses the name in between overflows instead of replacing it.
- `StoreOnly` skips the bare name even when it is free. `project restore` uses it for a dependency that shares a name with a selection.
  - It decides where a new artifact is written, not what answers to the name. An exact flat copy is still adopted.

## Locking

- Each target has a producer lock. There is no store-wide lock.
- Producer locks exist because a missing target has no inode to lock. Once the file exists, readers take a shared inode lock and removal takes an exclusive one.
- Publication is create-only. An exact target is adopted, and a conflicting target is never replaced.
- `Detach` hands a reserved target to a scheduler job by rewriting the lock with the job's identity.
  - The lock holds the pathname across the queue wait.
  - A job that never runs leaves a stale lock, which the next producer clears.

## Placing a file

- `InstallFile` names the destination from the keys inside the file, never from its filename. In the store the filename is the address.
- It copies. A hardlink would share mode bits and locks with the user's file and make `GC` count bytes a second link still holds. `Commit` refuses a symlink.
- A build always passes `StoreOnly`. It holds the producer lock on the flat target for its whole run, so trying flat placement would deadlock against itself.

## Promotion

- A person names the layer for every command that writes: `add`, `use`, `remove`, and `gc` when it deletes.
  - The same build can be in two layers. A command that picked one could change or delete the copy a whole group uses.
  - A command that only reads takes a layer as a filter.
- `Promote` only renames, and only inside each artifact's own root.
  - No identity leaves any reader's set, whatever their layers.
  - A project lock pins name and keys, not a path, so it still resolves both.
- The incumbent is demoted into that root's `store/` before the candidate takes the bare name, both under the bare name's producer lock.
  - A crash between them leaves both in `store/` with the name free. Re-running repairs it, and no `.part` sweep can eat it.
- An incumbent in use is demoted all the same. A rename keeps the inode, so the container's mount and its lock follow the file.
  - A protected incumbent is refused, since `chmod a-w` pins the name as well as the bytes.
- The directories of one layer, `$SCRATCH` and the home folder for the user layer, have one default between them.
  - A nearer one gives the name up to its own `store/`, or the layer would still give the other build.
- `Promote` sets the default of the layer it is given, even when a nearer one holds the name.
  - The person who maintains a shared layer often has a build of their own, and everyone else still gets the change.
  - The nearer build is reported, since the name still resolves to it for this person.
- The artifact cache is not updated. Its fingerprint check misses a renamed path, and the cache is per-user so it could not reach other readers anyway.

## Removal and collection

- `Remove` handles store entries only. A flat artifact answers to a bare name and belongs to `remove`.
- An entry that cannot be verified is addressed by its filename, and only for removal.
  - Nothing else can name it, so it would hold its space until deleted by hand.
  - The command asks first, since the file may be a good build that only failed to read.
- `GC` judges and deletes in one traversal, so the lock taken to judge an entry is still held when it is unlinked.
- Removal and a deletion by `GC` read the file itself, never only its cache record. A report by `GC` may trust the record.
  - A record says an earlier client verified the file. This client may not be able to.
- An entry is collectable when its exclusive lock is free, it is older than the grace, and it validated. Any uncertainty retains it.
  - An invalid entry is reported before its age is read. Each scan refreshes its atime, so the grace would hide it.
- Age is `max(atime, mtime, ctime)`, and the report names which decided.
  - A refreshed atime from a backup or indexer only retains an entry.
  - `GC` verifies an entry by reading it, which refreshes its atime too. So it stats every file before it reads any, and a deletion takes its ages from the report the person answered.
  - A `noatime` mount leaves the other two to answer.
- The grace is `store_gc_grace` in days, default 30. `--grace` overrides it.
- Deleting requires `--layer`, because the grace and the stores are per invocation.
- Abandoned `.part` files use a fixed 24-hour window. That is crash recovery, and it only asks whether a producer could still be writing.
- Reachability is never consulted. A manifest edge is not liveness, and no build dependency is ever installed, so every entry was asked for.
