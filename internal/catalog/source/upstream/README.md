# internal/catalog/source/upstream

Asks the places an `#AUTOUPDATE:` line names for the versions they have.

## Decisions

- It reads and never writes. What becomes of a file is `source`'s to decide.
- Certificates are verified, since what is read ends up in scripts that run.
- Each answer is kept for the run, a failure and a link check too, so lines that share an address ask once.

## Limits

- Building a connection has 5 seconds, so an unreachable host costs little.
- A connected request is given up after 20 seconds with no byte. A long download that keeps moving is not cut off.
  - An OCI registry has 20 seconds for each page of tags, with no limit of its own on connecting.
  - `git` is one command, so it has 20 seconds in all.
- A request is tried 3 times in all, after waits of 5 and 15 seconds, on no answer, HTTP 429 or 5xx.
  - It does not clear every timeout. A line that still fails stays as written until the next run.
- Paging fails at 200 pages. A cut list would read as removed versions.
- A reply is read up to 256 MiB, compressed or not.

## Link checks

- A server may refuse `HEAD` and serve the file, so a `HEAD` answered with a failure is asked again as a `GET` for one byte.
- A `HEAD` with no answer is not, since the same server would take as long again.
- The body of that `GET` is not read, since a server may send the whole file.

## Sources

- `github` reads releases and passes over drafts and pre-releases, whatever a tag looks like. A repository with only tags uses `source=git`.
- The token is sent to the GitHub API only.
- Docker Hub is read through its own API, which alone can search by `filter=`. A next page on another server is refused.
- Another registry is read through the OCI tag list, with the saved registry logins.
- A `pypi` release with no file that is not yanked is withdrawn: not added, and kept where it is listed.
- A gzip reply to `listing` or `xml` is known by its first bytes, since a file's name does not always say.
- `git` never prompts, and a query reaches it after `--`.
