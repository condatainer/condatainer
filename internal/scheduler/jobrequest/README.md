# internal/scheduler/jobrequest

What a script's job headers ask a scheduler for, before any job exists: `#NRANK:`, `#NNODE:`, `#NCPU:`, `#MEM:`, `#TIME:`, `#GPU:`, and `#NAME:`, `#OUTPUT:`, `#ERROR:`, `#PARTITION:`, `#ACCOUNT:`.

## Decisions

- The headers are parts that each kind's header struct embeds, so one decode reads the whole block and reports every problem at once.
  - A run script embeds `RunResources` and `Control`. A recipe embeds `Resources`, without ranks and nodes, one line each, which the scheduler takes as a request with no condition.
- It is a leaf under `scheduler`, not part of it. A recipe embeds a part, `catalog` imports `build/recipe`, and `catalog` and `scheduler` never import each other.
  - It imports nothing that leads to `scheduler`, so a recipe can embed its parts without `catalog` depending on `scheduler`.
- The native directives, such as `#SBATCH`, are not read here. The scheduler reads them and compares them with the parts.
- A value type holds the grammar, which the flags share: `-g` reads a `GPU` and `--name` a `Name`, so a flag and a header cannot disagree.
  - `GpuSpec` stays in `scheduler`, since the directive parsers fill it too. The scheduler converts a `GPU`.
- A value written is never empty. An empty `#MEM:` is refused, since it would look set and change nothing.
- Every value is checked when the file is read, whether or not its line is chosen, so a typo is caught whichever overlay is bound.

## Conditions

- Only a run script's resource line takes a condition, written `slot.NAME=VALUE`: `#MEM: 56G slot.genome=grch38`.
  - `NAME` is a slot or a group the script declares. A name it does not declare is refused when the script is read.
  - The caller binds the slots first and passes the exact overlay names. Nothing here resolves an overlay.
- A header with one line per key and no condition needs no choosing, so a part a recipe or a helper reads has no `slot.*` field, and the option is refused there.
- The first conditional line whose slots all match wins, wherever it is written. The line with no condition is the fallback, so its position does not matter.
  - A header has at most one line with no condition.
  - A header whose conditional lines all fail and that has no fallback is refused, since the scheduler's default would hide that the overlay has no entry.
- A header a command-line flag sets is not chosen, so it is never refused for matching nothing.
