---
title: Environment Overlay Issues
description: Fix an environment overlay that is in use, read-only, full, not shut down cleanly, owned by another user, or write-protected.
---

Find the message you see, and go to its section. The examples use `env.img`, an [environment overlay](../guides/environments.md): the file that holds the packages you install.

| The message says | Section |
|---|---|
| `currently in use` | [In use](#in-use) |
| `open for writing by another process` | [In use](#in-use) |
| `Read-only file system` | [Read-only](#read-only) |
| `No space left on device` | [Full](#full) |
| `not shut down cleanly` | [Not shut down cleanly](#not-shut-down-cleanly) |
| `belong to uid` | [Files of another user](#files-of-another-user) |
| `write-protected` | [Write-protected](#write-protected) |
| `not writable by you` | [Write-protected](#write-protected) |
| `cannot mount env.img for writing` | [Cannot mount for writing](#cannot-mount-for-writing) |
| `cannot remove earlier installation` | [An R package cannot be updated](#an-r-package-cannot-be-updated) |

## In use

```text
env.img is currently in use
env.img is open for writing by another process
```

Many containers can read an environment at the same time, but only one can write to it, and only while no other container has it open. See [Writable and read-only](../guides/environments.md#writable-and-read-only).

- **`currently in use`:** you want to write, and another container has it open.
- **`open for writing by another process`:** you want to read, and another container is writing.

Often it is a `condatainer e` shell that is still open in another terminal, or a job that is still running. Leave that shell, or wait for the job.

### Find what uses it

A helper keeps the environment open for writing until it ends. List your helpers, and stop one:

```bash
condatainer helper status             # What is running
condatainer helper stop code-server   # Stop it by name
```

For other jobs, list them and cancel one by its ID:

```bash
condatainer scheduler jobs
condatainer scheduler cancel <job_id>
```

For a program on the machine you are on, `lsof` shows its process ID in the `PID` column:

```bash
lsof env.img
```

If you cancel a job that was writing, [check the overlay](#not-shut-down-cleanly) before you use it again.

## Read-only

```text
Read-only file system
```

A program in the container tried to change the environment, but `exec` and `run` open it only for reading. Leave the container, and open it for writing:

```bash
condatainer e env.img                    # Writable by default
condatainer exec -w -o env.img bash      # Add -w to exec or run
```

## Full

```text
No space left on device
```

The environment has no space left, or it holds as many files as it can. Leave the container, look at both, and make it larger:

```bash
condatainer inspect env.img                 # Space and number of files
condatainer overlay resize env.img -s 30G   # The new size
```

A larger environment can also hold more files. To free space instead, run `mm clean -a` inside the container. It removes downloaded package files that are no longer needed.

## Not shut down cleanly

```text
env.img was not shut down cleanly. Run `condatainer overlay check env.img` to check it.
```

The last container was stopped before it closed the environment, for example because its job reached the time limit. You can still open it, but check it first, while no container uses it:

```bash
condatainer overlay check env.img
```

The check repairs what it can without losing anything. If the environment needs more than that, it says so:

```text
env.img has errors that need a full repair, which can lose files.
Copy it first, then run: condatainer overlay check --repair env.img
```

Copy it, then repair it:

```bash
cp env.img env-copy.img
condatainer overlay check --repair env.img
```

Then check that your packages still work. If something is missing, create the environment again, or go back to the last `env.sqf` you froze.

## Files of another user

```text wrap
The files in env.img belong to uid 1001, not you (uid 1000). Run `condatainer overlay chown /path/env.img` to take ownership of them.
```

Someone else created this environment, so its files belong to them. In your own copy, make the files yours:

```bash
condatainer overlay chown env.img
```

See [Fix ownership](../guides/environments.md#fix-ownership) for the other options.

## Write-protected

```text
env.img is write-protected
env.img is not writable by you (owner: alice)
```

**`write-protected`:** the file is yours, and its write permission was removed, which protects it from changes. To change it, give the permission back:

```bash
chmod u+w env.img
```

**`not writable by you`:** the file belongs to someone else. Make a copy, and make the files in it yours:

```bash
cp env.img my-env.img
condatainer overlay chown my-env.img
```

## Cannot mount for writing

```text wrap
cannot mount env.img for writing: fuse2fs 1.47.1 (/usr/bin/fuse2fs) has a bug that silently corrupts a file overwritten with shorter content. Unset host_apptainer to use the toolchain's apptainer, which ships a fixed fuse2fs
```

The `host_apptainer` [setting](../guides/config.md) chooses the cluster's own Apptainer, the program that runs containers. That one uses a tool that can damage files in the environment without an error. Go back to the Apptainer that comes with CondaTainer:

```bash
condatainer config remove host_apptainer
```

If it is not installed yet, run `condatainer update --libexec` first.

## An R package cannot be updated

```text
ERROR: cannot remove earlier installation, is it in use?
```

R shows this when a package is in the frozen `env.sqf`, and you update it for the second time since that freeze. The version you had still works.

Leave the container, and [freeze](../guides/environments.md#freeze) the environment again. Then create a new `env.img`, and update the package:

```bash
condatainer overlay freeze env.img
condatainer overlay create
```
