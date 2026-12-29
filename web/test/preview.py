#!/usr/bin/env python3
"""Start or stop a dashboard with fake jobs, for looking at the pages.

  preview.py start [--port N]   start it, or restart it with a fresh copy of the binary
  preview.py stop               stop it

Everything it writes is under tmp/web-preview. The dashboard asks for no token.
The Start page lists the scripts in web/test/preview-helpers. None can be started:
no job is submitted, and there is no base image to run one here.
The helper manager also has outdated, added and hidden helpers. The Files page has
sample files under the preview's home folder.
"""

import argparse
import hashlib
import json
import os
import shutil
import signal
import socket
import subprocess
import sys
import time
import urllib.request
from datetime import datetime, timedelta, timezone
from pathlib import Path

REPO = Path(__file__).resolve().parents[2]
BUILT = REPO / "bin" / "condatainer_go"
DIR = REPO / "tmp" / "web-preview"
BINARY = DIR / "condatainer"
RECORD = DIR / "server.json"
LOG = DIR / "server.log"
STATE = DIR / "state" / "condatainer"
PROJECTS = "/scratch/demo/projects/"
HELPERS = Path(__file__).resolve().parent / "preview-helpers"
# Overlays the demo helpers name, each an empty file.
OVERLAYS = ["demo-tool/2.0", "demo-tool/1.0", "demo-lang/3.1", "demo-lang/3.0", "demo-data/2026", "demo-data/2025"]


# Helpers recorded as added whose copy differs from the one the sources offer.
OUTDATED = {"jupyterlab": "Jupyter Lab"}
# A helper added from the sources as it is, which takes a network connection.
ADDED = "code-server"
# A demo helper with a second copy in the user layer, which hides the first.
HIDDEN = "demo-plain"
# Sample files for the Files page, under the home folder. A name ending in / is a folder.
FILES = [
    "projects/rnaseq/README.md",
    "projects/rnaseq/run_alignment.sh",
    "projects/rnaseq/counts.tsv",
    "projects/rnaseq/data/sample_A_R1.fastq.gz",
    "projects/rnaseq/data/sample_A_R2.fastq.gz",
    "projects/rnaseq/results/",
    "projects/a-very-long-folder-name-to-show-how-the-table-cuts-it/a_very_long_file_name_that_does_not_fit_the_column_2026-12-29.log",
    "notebooks/analysis.ipynb",
    ".bashrc",
]


# ── Fake jobs ────────────────────────────────────────────────────────────


def fake_run(name, status, started, walltime, port, ended=None, link=False, msg=None, **fields):
    """Return one history record and its last message. Times are hours, counted back from now.

    The run is local, with no job ID, no lock file and no port. Stop then has
    nothing to cancel or signal, and the server opens no tunnel for it.
    """
    now = datetime.now(timezone.utc)
    start = now - timedelta(hours=started)
    run_id = f"{name}-{start:%Y%m%d-%H%M%S}"
    run = {
        "id": run_id,
        "name": name,
        "job_id": "",
        "runner": "local",
        "node": "",
        "port": 0,
        "cwd": PROJECTS + "demo",
        "walltime_secs": int(walltime * 3600),
        "url_path": "",
        "external_url": f"http://{run_id}.localhost:{port}/" if link else "",
        "started_at": start.isoformat(),
        "status": status,
        **fields,
    }
    if ended is not None:
        run["ended_at"] = (now - timedelta(hours=ended)).isoformat()
    return run, msg


def fake_runs(port):
    """Return the runs of the Jobs and History pages, oldest first."""
    deep = PROJECTS + "single-cell/a-very-long-folder-name/"
    long_msg = (
        "A long last message, to show how the card cuts the text when it does not fit "
        "the width of the card on the Jobs page, whatever the size of the window is"
    )
    code_msg = "Connect from your computer:\n```\nssh -L 8080:demo-node-05:8080 user@cluster\n```\nThen open `localhost:8080`"
    return [
        fake_run("rstudio-server", "done", 75, 8, port, ended=70, cpu=4, mem="32G"),
        fake_run("jupyter-lab", "failed", 50, 4, port, ended=49.8, cpu=2, mem="8G"),
        fake_run("vscode-tunnel-with-a-long-helper-name", "running", 47, 96, port, msg=long_msg,
                 node="demo-node-12", cwd=PROJECTS + "atac"),
        fake_run("code-server", "done", 30, 12, port, ended=20, cpu=4, mem="16G"),
        fake_run("rstudio-server", "running", 20, 48, port, link=True, msg="RStudio Server is ready",
                 node="demo-node-07", cwd=deep + "2026-12-integration-of-all-samples/analysis/notebooks",
                 env_overlay=deep + "env.img", cpu=16, mem="128G", gpu="a100:1"),
        fake_run("code-server", "running", 2.5, 72, port, link=True, msg="Password: `demo-password`",
                 node="demo-node-01", cwd=PROJECTS + "rnaseq",
                 env_overlay=PROJECTS + "rnaseq/env.img", cpu=4, mem="16G"),
        fake_run("jupyter-lab", "starting", 0.05, 24, port, msg="Checking packages",
                 node="demo-node-03", cwd=PROJECTS + "notebooks", cpu=2, mem="8G"),
        fake_run("demo-singleton", "running", 1, 24, port, link=True, msg=code_msg,
                 node="demo-node-05", cpu=2, mem="8G"),
        fake_run("igv", "pending", 0.02, 24, port, cwd=PROJECTS + "variants", cpu=2, mem="8G"),
    ]


def write_history(runs):
    """Replace the fake runs of the last start."""
    shutil.rmtree(STATE / "helper", ignore_errors=True)
    for run, _ in runs:
        (STATE / "helper" / run["id"]).mkdir(parents=True)
        (STATE / "helper" / run["id"] / "job.log").write_text("A fake run, for looking at the page.\n")
    history = "".join(json.dumps(run) + "\n" for run, _ in runs)
    (STATE / "helper-history.jsonl").write_text(history)


def write_helpers():
    """Replace the demo helpers and the overlays they name."""
    scripts, images = DIR / "root" / "helper-scripts", DIR / "root" / "images"
    for folder in (scripts, images):
        shutil.rmtree(folder, ignore_errors=True)
    shutil.copytree(HELPERS, scripts)
    added = {}
    for name, desc in OUTDATED.items():
        body = f"#!/bin/bash\n#DESC: {desc}, an old copy\n"
        (scripts / name).write_text(body)
        added[name] = {"source": "default", "sha256": hashlib.sha256(body.encode()).hexdigest()}
    (scripts / ".installed.json").write_text(json.dumps({"schema_version": 1, "helpers": added}))
    user = DIR / "data" / "condatainer" / "helper-scripts"
    shutil.rmtree(user, ignore_errors=True)
    user.mkdir(parents=True)
    shutil.copy2(HELPERS / HIDDEN, user / HIDDEN)
    images.mkdir()
    for name in OVERLAYS:
        (images / (name.replace("/", "--") + ".sqf")).touch()


def write_files():
    """Replace the sample files of the Files page."""
    home = DIR / "home"
    for top in {name.split("/")[0] for name in FILES}:
        path = home / top
        if path.is_dir():
            shutil.rmtree(path)
    for name in FILES:
        path = home / name
        if name.endswith("/"):
            path.mkdir(parents=True, exist_ok=True)
            continue
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(f"A sample file: {path.name}\n")


def add_helper(port):
    """Ask the server to add ADDED, and report whether it took the request."""
    body = json.dumps({"names": [ADDED]}).encode()
    request = urllib.request.Request(
        f"http://127.0.0.1:{port}/api/helpers/add", data=body, headers={"Content-Type": "application/json"}
    )
    try:
        urllib.request.urlopen(request, timeout=30).close()
    except OSError:
        return False
    return True


def send_messages(runs, port):
    """Give each card its last message, and report whether every card shows it.

    The server shows only messages written after it has read the history, so
    they are sent again until the cards have them.
    """
    want = {run["id"]: msg for run, msg in runs if msg}
    for _ in range(5):
        for run_id, msg in want.items():
            event = {"type": "msg", "ts": datetime.now(timezone.utc).isoformat(), "level": "info", "text": msg}
            with open(STATE / "helper" / run_id / "events", "a") as f:
                f.write(json.dumps(event) + "\n")
        time.sleep(2)
        with urllib.request.urlopen(f"http://127.0.0.1:{port}/api/helpers", timeout=10) as r:
            shown = {j["id"]: j.get("last_message") for j in json.load(r)}
        want = {i: m for i, m in want.items() if shown.get(i) != m}
        if not want:
            return True
    return False


# ── Server ───────────────────────────────────────────────────────────────


def read_record():
    try:
        return json.loads(RECORD.read_text())
    except (OSError, ValueError):
        return {}


def is_ours(pid):
    """Report whether pid is a server started from this folder's binary."""
    try:
        args = Path(f"/proc/{pid}/cmdline").read_bytes().split(b"\0")
    except OSError:
        return False
    return args[0] == os.fsencode(BINARY)


def stop():
    """Stop the recorded server and return its PID, or None when none runs."""
    record = read_record()
    pid = record.get("pid")
    if not pid:
        return None
    if record["host"] != socket.gethostname():
        sys.exit(f"The preview was started on {record['host']}. Stop it there, or delete {RECORD}.")
    stopped = None
    if is_ours(pid):
        os.kill(pid, signal.SIGTERM)
        deadline = time.time() + 15
        while is_ours(pid):
            if time.time() > deadline:
                sys.exit(f"The preview (PID {pid}) did not stop.")
            time.sleep(0.1)
        stopped = pid
    # The port stays recorded, so the next start uses it again.
    RECORD.write_text(json.dumps({"port": record["port"]}))
    return stopped


def port_is_free(port):
    with socket.socket() as s:
        s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        try:
            s.bind(("127.0.0.1", port))
        except OSError:
            return False
        return True


def choose_port(asked):
    """Return the asked port, else the last one, else a free one."""
    if asked:
        if not port_is_free(asked):
            sys.exit(f"Port {asked} is in use.")
        return asked
    last = read_record().get("port")
    if last and port_is_free(last):
        return last
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def server_env():
    """Return an environment with every CondaTainer folder under DIR and no setting from the shell."""
    env = {k: v for k, v in os.environ.items() if not k.startswith("CNT_")}
    folders = {
        "HOME": "home",
        "CNT_ROOT": "root",
        "XDG_CONFIG_HOME": "config",
        "XDG_DATA_HOME": "data",
        "XDG_STATE_HOME": "state",
        "XDG_CACHE_HOME": "cache",
        "XDG_RUNTIME_DIR": "run",
    }
    for name, folder in folders.items():
        (DIR / folder).mkdir(mode=0o700, parents=True, exist_ok=True)
        env[name] = str(DIR / folder)
    env["CNT_CONFIG_SERVER_REQUIRE_TOKEN"] = "false"
    # Start on a demo helper must never reach the cluster.
    env["CNT_CONFIG_SCHEDULER_SUBMIT_JOB"] = "false"
    env["CNT_CONFIG_DEFAULT_DISTRO"] = "ubuntu24"
    return env


def wait_until_up(proc, port):
    deadline = time.time() + 20
    while time.time() < deadline and proc.poll() is None:
        try:
            urllib.request.urlopen(f"http://127.0.0.1:{port}/", timeout=2).close()
            return
        except OSError:
            time.sleep(0.2)
    if proc.poll() is None:
        proc.terminate()
    sys.exit(f"The preview did not start. See {LOG}.")


def start(asked_port):
    if not BUILT.exists():
        sys.exit("No binary to run. Run `make build` first.")
    # A refused port leaves the running preview alone. Its own port is free once it stops.
    if asked_port and asked_port != read_record().get("port") and not port_is_free(asked_port):
        sys.exit(f"Port {asked_port} is in use.")
    stop()
    port = choose_port(asked_port)
    env = server_env()
    # Renamed into place, since a running binary cannot be written over.
    fresh = BINARY.with_suffix(".new")
    shutil.copy2(BUILT, fresh)
    fresh.replace(BINARY)

    STATE.mkdir(parents=True, exist_ok=True)
    runs = fake_runs(port)
    write_history(runs)
    write_helpers()
    write_files()
    with open(LOG, "w") as log:
        proc = subprocess.Popen(
            [str(BINARY), "_server_daemon", "--port", str(port)],
            cwd=DIR, env=env, stdin=subprocess.DEVNULL, stdout=log, stderr=log, start_new_session=True,
        )
    RECORD.write_text(json.dumps({"pid": proc.pid, "port": port, "host": socket.gethostname()}))
    wait_until_up(proc, port)
    if not add_helper(port):
        print(f"{ADDED} was not added.", file=sys.stderr)
    if not send_messages(runs, port):
        print("Some job cards have no last message.", file=sys.stderr)
    print(f"Preview: http://127.0.0.1:{port}/  (PID {proc.pid}, no token)")
    print("Stop it with: make web-preview-stop")


def main():
    parser = argparse.ArgumentParser(description="Start or stop a dashboard with fake jobs.")
    commands = parser.add_subparsers(dest="command", required=True)
    start_cmd = commands.add_parser("start", help="start it, or restart it")
    start_cmd.add_argument("--port", type=int, help="port to listen on (default: the last one, else a free one)")
    commands.add_parser("stop", help="stop it")
    args = parser.parse_args()
    if args.command == "start":
        start(args.port)
        return
    pid = stop()
    print(f"Stopped the preview (PID {pid})." if pid else "No preview is running.")


if __name__ == "__main__":
    main()
