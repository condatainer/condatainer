# internal/runtime/proxy

SSH tunnel and proxy for HPC compute nodes, and the transports the dashboard uses to reach a helper.

## Modes

- Shared: started on a login node, binds `0.0.0.0`, lives until stopped.
- Per-job: started on a compute node inside the job, binds `127.0.0.1`, lives until the job ends.

## Tunnel

- The Go SSH library is tried first, then system `ssh -D` on a Unix socket.
- `ssh -D` on a loopback port is never tried. OpenSSH's SOCKS listener takes no login, so any user on the node could use it and skip the proxy's token.
  - A start where both methods fail names both reasons. No setting brings the port back.
- The socket is in a directory of its own, made `0700`, and the start refuses one that is not the user's with exactly that mode.
  - The directories that hold state and tmp files are shared with the group on purpose, so the socket cannot sit in them.
- An app's socket on the node is reached over the Go client as it is, and over system `ssh` with `-L` next to `-D`.
  - `-D` takes only a host and a port, and it stays for the gate's port.
  - `ssh` reads `:`, `%` and `$` in a forwarded path. A socket path with one is not forwarded, and the port is used.
- Go SSH comes first to save process count.
  - A login node often limits how many processes a user can run.
  - The Go client is in-process, so a tunnel costs no extra process.
  - One authenticated SSH connection carries every proxied connection.
- The dashboard's reverse proxy uses the same function, with its own socket path per tunnel, since it can hold tunnels to several nodes.
- The Go client sends a keepalive every 60 s. A keepalive that fails or gets no reply within 30 s closes the client, so the dashboard reopens the tunnel.
  - A silent drop would otherwise wait for TCP to give up, which takes many minutes.

## Login

- Both protocols ask for a login. HPC nodes are shared, so a port with none serves every user who can reach it.
  - A per-job proxy on `127.0.0.1` is open to the other users of that node.
  - A shared proxy on `0.0.0.0` is open to its network.
- The user name is `condatainer`. The password is a token of 16 random bytes in hex.
  - 128 bits needs no rate limit. Hex needs no escaping in a proxy URL, and SOCKS5 allows 255 bytes.
  - HTTP answers `407` with `Proxy-Authenticate: Basic`. SOCKS5 offers only the user name and password method and answers `0xFF` to a client that offers no other.
  - The compare is constant time.
  - A connection that sends no login in 10 s is closed. A proxy started with no token refuses to run.
- The token is in the PID file, which is `0600`. A job's proxy variables carry it in the address, so `curl`, `pip`, `git`, `conda` and Go's client use it with no change.
- Only `proxy url` and `proxy export` print it, for a program to read. Messages and the log print the address without it.
- The login crosses the network in clear text. It keeps out other users who reach the port, not root and not a tap on the network.
- A shared proxy makes a new token at each start, so a job that kept an old address gets a `407`.
- A per-job proxy started again takes the port and token of the one before, from the job's `http_proxy`.
  - A program reads its proxy address once, so an editor or an R session started earlier could not follow a new one.
  - The variable is in every process of the job already, so no file is needed to remember them.
  - The daemon reads it from its environment, never from an argument, which other users can see.
  - A shared proxy does not stand in for it, since those programs do not know the shared address.
  - A port that another program took is not waited for. The start uses a new address and token, and says so.

## Plain HTTP

- The HTTP side serves CONNECT tunnels and plain requests with an absolute `http://` address.
  - A client sends an `http://` URL to its proxy as a plain request, and only `https://` as a tunnel. Go's `net/http` reads `http_proxy` and `https_proxy` and not `all_proxy`, so it needs this for `http://`.
- A plain request is sent on with `Connection: close`, and the answer is copied unread. A body of any kind passes, and nothing is parsed.
- One request is served per connection. A client that keeps the connection open for more asks again.

## Reconnect

- A lost tunnel is opened again by the same daemon, on the same port and with the same token.
  - A program reads its proxy address once, when it starts.
- It tries 5 times, after 5, 10, 20, 40 and 60 s, and then the proxy ends.
  - This covers a short drop. After a longer one the job's step has failed anyway, and a proxy that waits only delays each request until it fails.
  - A tunnel that lasted less than a minute does not start the count again. A login node that accepts and drops would otherwise see a flood of logins.
- A connection that comes while the tunnel is lost waits for it, up to the dial limit.
- Transfers open at the loss are lost, since they lived in the old SSH connection.
- The first tunnel is not retried. A start that cannot connect fails, so its reason is seen.
- The PID file holds since when the connection is lost. The port still answers then, so `proxy status` could not tell otherwise.

## Stop log

- A shared proxy appends its start and its end to `proxy.log` in the state directory, and keeps the last 50 lines.
  - A lost connection and a reconnect are written too, with the reason of the loss.
  - `proxy status` prints the last line when the proxy is not running.
  - A SIGKILL or a restart of the node writes nothing. A log that ends with anything but a stop says so.
- The PID file is the only way to find a proxy, so it goes only when the proxy is known to be gone.
  - From another node, a port that does not answer may be blocked there, and the proxy may run. `proxy status` leaves the file.
  - `proxy start` and `proxy stop` ask the node over SSH. A node that cannot be reached is an error that names the file.
  - A PID is a proxy only when its command line says so. After a restart of the node the number can belong to another program.
  - A daemon that ends removes the file only while it names itself, since a newer one may have written its own.
- The port is taken before the PID file is written and the start reported, so a start on a used port fails.
- The daemon writes the line, not the status command. Only the daemon knows what ended it.
- The tunnel keeps the first reason set. The keepalive sets its own before it closes the client, so the connection error that follows does not replace it.
- A per-job proxy has no log file. Its events are printed to stderr, which is the job log when `proxy start` ran with stderr on a file.
  - A pipe or a terminal is never handed to the daemon, since a daemon holding it could keep the session from closing.
  - A proxy that the job's end kills writes nothing.

## Dial limit

- The proxy waits 10 s for its onward connection, the same limit as a client's connect timer.
  - A client with no timer of its own, such as `curl` or a Conda solver, gets a 502 or the SOCKS5 failure code instead of waiting.
- A dial whose client closed first is cancelled.
  - The client sends nothing until it is answered, so a read that ends means it left.
- The Go SSH client cannot cancel a channel open. A connection that arrives after its dial was cancelled is closed.

## Job environment

- Inside a scheduler job, the command puts the job's proxy into its own environment before any client is made.
  - The node-local proxy is used, else the shared one.
  - One place covers every client and every program the process starts.
- A container gets the variables from the host environment, which apptainer passes on. Nothing injects them as `APPTAINERENV_*`, which would replace a proxy the user set.
- A proxy variable the user set is never replaced, and `no_proxy` is never replaced.
  - One of `http_proxy`, `https_proxy` or `all_proxy` set leaves all of them alone.
- The proxy commands do not set it. A daemon must not route through its own proxy.
- net/http reads the environment once, so it is set at the start of the command.

## Exec transport

- Some clusters only allow connections that belong to a job. SSH to a compute node fails, or its ports are filtered.
- The dashboard then uses the scheduler's exec-into-job command to run a relay on the node.
  - The command's stdin and stdout become one bidirectional stream to the helper.
  - Only SLURM has such a command.
- The relay is this binary's hidden `_proxy_relay`, not an interpreter. A cluster cannot be assumed to provide Python.
- Each frame ends with a newline, because `srun` holds input back until a newline or EOF.
- Only loopback ports and Unix sockets are allowed, so a relay is no way to another host.
- Each connection has a window of 4 MiB in each direction, and the reader grants more as it passes data on.
  - Both sides read one stream of frames for every connection, so neither may wait for a slow reader. A paused download would hold up every page of the helper.

## Exec liveness

- The dashboard pings the relay every 30 s, and the relay answers.
  - Any frame from the node counts as a sign of life.
  - A relay silent for 90 s is killed, which closes `done` so the dashboard reopens it.
  - The ping is also traffic on an otherwise idle connection.
- A dial the node does not answer within 15 s kills the relay and fails with an error of its own.
  - The node's own dial gives up after 10 s, so 15 s never cuts a slow service short.
  - The error is not a context error. The reverse proxy takes a cancelled context for a client that left, and does not evict on it.

### srun

- The stream between `srun` and the node is one TCP connection with no keepalive.
- A path that forgets an idle connection drops it with no reset, and `srun` keeps running.
- The relay command runs in its own process group, and a dead relay is killed as a group.
  - `srun` runs a helper process that can hold the pipe open.
