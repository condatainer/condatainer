# internal/server

The dashboard HTTP server and the reverse proxy to helper services.

## Binding

- The server listens on `127.0.0.1` only. A remote user reaches it through an SSH port forward.
- A helper link carries the port of the browser's address bar, not the server's own. A forward may use a different local port.

## PID file

- Each login node has its own file in the shared state directory, so a server can be found and stopped from another node.
- The file is the only way to find a server, so it goes only when the server is known to be gone.
  - Another node is asked over SSH. One that cannot be reached is reported as unknown, and its file stays.
  - A PID is a server only when its command line says so. After a restart of the node the number can belong to another program.
- A stop waits for the server to end. A restart that did not would find the old server still on its port.
- A restart on a new port checks that port before it stops the server, so a refused one leaves the server running.
- The port of the first start is saved, picked or given. An SSH forward and the browser's sign-in both hold for one port only.
  - It is saved once the server runs on it, so a port that cannot be used is never kept.
  - A port that is in use is an error. A server on another port could not be reached through the user's forward.

## Socket worker

- `server worker --socket PATH` serves the dashboard on a Unix socket. File permissions are the whole lock, so it asks for no token.
- The socket directory is the user's own and closed to others.
- The socket is created under a umask of 0177, so it is never visible with wider rights.
  - In a setgid directory it is then set to 0660, so the front's group can connect.
  - In any other directory it stays 0600, since the user's own group is often a whole lab.
- The front's `X-Forwarded-Proto` reaches a helper app, when it is `http` or `https`. The proxy sets `http` itself, which is wrong behind HTTPS.
  - Only the worker trusts it, since its one client is the front.
- A worker holds an exclusive `flock` on `PATH.lock` until it exits. A second worker cannot take it and stops.
  - Two workers that start together then cannot remove each other's socket.
  - The lock file is never removed, since a removed lock file lets two workers lock different files.
  - The lock needs a local disk.
- With the lock held, a socket that answers still stops the start, since systemd may own it. One that refuses connections is replaced.
- A file at the path that is not a socket is never removed.
- The mode comes from the command alone, not from config, because a user's config overrides the site's.
  - Helpers are always served under `/h/{id}/`. A helper with no path mode is refused at submit.
  - No request is routed by a `.localhost` host name.
- Without a token, a page on another origin could use the user's logins at the front.
  - A request that changes something, or a WebSocket upgrade, is refused when its `Origin` names another host.
  - The check does not read `Content-Type`, since a cross-site form can send JSON as `text/plain`.
  - It runs before the proxy, which rewrites `Origin` to the backend address.
- A helper with no path mode cannot be opened through the worker, and the dashboard says so.
  - Start is disabled for such a helper, and its text is the reason.
  - A running subdomain run shows a disabled button with the reason in place of its link, since `{id}.localhost` would reach the dashboard again.
  - Both follow `helper.PathOnly`, so a server with `server.helper_url=path` does the same.
- The worker exits when it has been idle for `server.worker_idle`, 30 minutes by default.
  - Idle means no request in flight and no running task. An open dashboard or helper tab is a request in flight.
  - An open connection with no request does not count, since a front may hold one open or close it after each request.
  - The count is taken in the handler, since Go stops tracking a hijacked WebSocket connection.
  - The time restarts when a task ends, so a long build does not make the worker exit as it finishes.
  - A user's own config overrides the site's value. 0 turns the exit off.
- Without `--socket`, the worker serves the socket that systemd passes as fd 3.
  - It is taken only when `LISTEN_PID` is the worker's own pid and `LISTEN_FDS` is 1. Any other value is refused.
  - systemd owns the socket, so the folder, mode and stale-file checks do not apply, and the file is left in place on exit.
  - The descriptor is closed on exec and the variables are unset, so a helper's child process does not inherit the socket.
  - A socket that is not a Unix stream socket is refused.
- `server launch DIR` is the start for a front that runs commands through `sudo`. It takes one fixed argument, so a sudoers rule can name the whole command line.
  - The socket is `DIR/<user>/server.sock`, with the user taken from the process. The front cannot choose another path.
  - It starts the same worker with no input or output and in a session of its own, then waits for the socket to answer.
  - It checks the path and the directory itself, so a wrong setup is reported there, not lost in the worker's log.
  - Several launches together start several workers. The lock leaves one, and every launch returns when it answers.
- The server finishes closing its tunnels before the process exits, after a signal or an idle exit.
- It writes no PID file. A connection says whether it is alive.
- It runs beside a server with a port. Both read and write the same state files.

## Token

- The listening port is open to every user of the login node, so every request needs the owner's token, for every route and every helper.
- The token is one file per user, `server.token` in the state directory, mode 0600. A server never passes it as an argument.
  - It outlives every server. Login nodes that share a home share the token.
  - A running server starts a read of the file at least every 3 seconds while it serves requests, and when a request does not match. It does not watch the file, because another node's write on NFS raises no event.
  - A file that is missing, short, has other characters than letters, digits and `. _ ~ -`, or is readable by group or others is not used. The server keeps the token it has. A starting server stops.
- The token is replaced after `server.token_days` days, 30 by default. The age is the modification time of the file, so a hand edit and `--rotate-token` both reset it.
  - A running server and a starting server both replace an old token. Every browser then signs in again.
  - A node reads the file again before it writes. If another node already replaced the token, it takes that one. Two nodes that replace together each write a token, and the last wins.
  - `server.token_days` is the age of the token, not of a browser's cookie.
  - The age is read from the open file, not from a `stat`, because NFS can serve a stat from its attribute cache.
  - The read runs outside the lock, one at a time. A request that finds the last read older than 3 seconds waits up to 200 ms for it, so a token replaced while the server was quiet is refused at once.
  - The other requests of that interval are judged by the token in memory. A stalled NFS read costs one request 200 ms and never holds up the rest.
  - A request that does not match waits up to 1 second for the read it started, so a token just written works at once. After that it gets 401.
- A sign-in link carries `?cnt_token=`. The server sets a cookie for that host and redirects to the URL without it.
  - The parameter is not `token`, because a helper app puts its own `token` in its links.
  - The cookie is `cnt_token_{port}` with the port the browser used, so two forwarded servers on one host keep apart.
  - `SameSite=Lax`, not `Strict`. A dashboard link to a helper is a cross-site navigation, and `Strict` would drop the cookie on it.
  - The cookie lives 400 days on the dashboard and on a name origin. On an id origin it ends with the run, like a helper's own cookies.
- A click on a helper link in the dashboard goes to `/go`, which mints a ticket and redirects to the helper with it.
  - A helper origin has its own cookie jar, so the dashboard's sign-in does not reach it. The ticket signs it in without the page holding the token.
  - A ticket works once, for 30 seconds, and only for the host it was minted for. It lives in this process, so it works against the node that minted it.
  - `/go` refuses any link that is not `http://{label}.localhost:{port}/...` on the port the dashboard was reached on.
  - The helper origin answers the ticket with a page that goes on to the link, not a redirect.
  - A redirect chain that starts on the dashboard stays cross-site to the browser, even through the helper's own redirects. VS Code `serve-web` refuses its cookie on a cross-site request without `tkn`.
  - `/go` adds a ticket with the token off too, so the hop still happens.
- A command prints a link with the token, and the dashboard never does. `TokenLink` is called only from the places a command prints, so task output and the API stay plain.
- The proxy removes the server's cookies from a request before the helper sees it.
- `server.require_token` off lets every request through and creates no file.

## Helper links

- A run is served on one route, the one its URL mode names. The mode is stored in the run when it is submitted.
  - The mode decides how the app is launched, so it cannot change after submit. A base app started with a prefix breaks at the root, and a root app breaks under a prefix.
  - The other route answers 404.
  - A run with no stored mode is a subdomain run.
- A subdomain run is served on its own origin, `{id}.localhost:{port}`. The proxy forwards the whole path as it is.
  - A helper app is built for the root of its origin, so no path needs a rewrite.
  - `{name}.localhost` goes to the earliest submitted running subdomain helper of that name.
  - Its origin never changes, so the browser keeps the app's own settings, layout and trust. An id origin is new on every run.
  - A name link never edits a response.
  - A request is routed by its `Host` suffix `.localhost`. Any other host gets the dashboard.
- A path run is served at `/h/{id}/` on the dashboard's origin.
  - `strip` removes the prefix before forwarding. `base` keeps it, for an app that was given the prefix.
  - Only an id is routed. There is no name link, because one origin already keeps the layout and the trust.
  - `/h/{id}` redirects to `/h/{id}/` with a relative `Location`, so a proxy in front can add its own prefix.
  - The dashboard link is relative, so it holds on any host. A terminal gets an absolute link.
  - A response is never edited. The `Location` rewrite and the id-link cookie cap belong to the subdomain proxy.
  - The sign-in cookie of the dashboard covers it. A ticket and `/go` are for subdomain links only.
- The proxy rewrites `Host` and `Origin` to the backend address, so the app's own host and origin checks pass.
- An app behind `_helper gate` is reached at its own socket first. The gate's port is the fallback.
  - The socket is private to the user and asks for no token, so the proxy sends none and the app never sees one.
  - One request is tried when the proxy opens. A connection alone would not do, since system `ssh` accepts one before it reaches the node.
  - A site can forbid sockets over SSH, or give each job its own `/tmp`.
  - `helper.connect=direct` to another host needs a port, so it goes to the gate.
- The proxy sends the token of a run at the gate's port, so the sign-in to the dashboard is the only one a user does.
  - The token is read from the run's events when a connection opens. It is never put in the run's record, since the API sends that to the browser.
  - A run whose events cannot be read is not opened. Without the token every page would answer 401 for as long as the connection lives.

## Cookies of an id link

- A cookie set through an id link gets at most the time left in the run's walltime, and at least 1 day.
  - The id link is never opened again after the run, so its cookies would otherwise stay in the browser until their own age ends.
  - The floor keeps a cookie alive when little walltime is left.
- A run with no known walltime gets 7 days.
- Only `Max-Age`, or `Expires` when there is no `Max-Age`, is edited. A session cookie is not touched.
- `localStorage`, IndexedDB and service workers have no age, so the cap does not reach them. The user clears site data for `localhost`.
- The server cannot read or delete another origin's cookies. The cap is the only control it has.

## Helper list

- The list reply holds every active run and one page of finished runs. A page is 50 runs.
  - Active runs are few and are always in the first reply. A later page holds finished runs only.
  - A long history sent whole makes the dashboard slow to load and to refresh.
- Finished runs are ordered by end time, then id, newest first. A page continues from the last run it held, not from an offset.
  - An offset would repeat or skip runs when a run ends or is removed between two requests.
  - The cursor still works when the run it names was removed.
- `X-Total-Count` is the number of finished runs that match. The page uses it to tell whether more remain.
- How many runs the disk keeps is `helper.history_limit`. Paging only changes how many are sent at once.

## Helper jobs that run again

- The tunnel closes as soon as a run is stopped, and a new `ready` opens one to the new node.
- An answer that the job is waiting counts only when it was asked for 30 seconds after the start. A scheduler can answer from an older record.
- Ended runs are checked every 30 seconds for a later start, since each check reads the disk.

## Job messages

- The detail panel gets a run's messages from one stream: a replay of the events file, then live messages.
- The watcher publishes live messages from its own read of the file, at its own pace. It can be behind the file by a tick, or, for a directory over a minute old, by the minute it leaves a run with no history entry.
  - A message can reach the stream through both the replay and the watcher.
- Every message carries the offset just after its line in the events file. The stream drops a live message whose offset the replay already covered.
  - A message count or a timestamp cannot tell the two copies apart. The offset can.
- The stream subscribes before it reads the file.
  - Reading first loses a message the watcher publishes between the read and the subscribe.
- A subscriber's channel holds 32 messages, and a publish to a full one is dropped. The broker marks that subscriber, and the stream reads the file again from the offset it has sent up to.
  - The file is the record. The channel only carries messages sooner than the next read.
- A line without a newline that does not parse is a write in progress. Readers leave it for the next read, so an offset never lands inside a line.

## GPU suggestions

The start form suggests a GPU type only where the job request carries one.

- Slurm: each type is listed.
  - With a default partition, a type is listed once for each partition that has it. A job sent without a partition goes to the default, and a type that partition lacks fails at submit.
  - Picking a type from another partition fills the partition field, so the pick can run.
  - With no default partition, the site routes jobs itself, so each type is listed once, with no partition.
- LSF: each type is listed once. The request names the model, and LSF does not report which queue has it.
- PBS: nothing is listed. The request carries a count alone, so every GPU is the generic `gpu`, which is left out.
- HTCondor: nothing is listed, for the same reason.
