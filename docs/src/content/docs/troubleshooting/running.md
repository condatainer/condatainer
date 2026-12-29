---
title: Running Issues
description: Fix a container or a build that fails because the system blocks user namespaces, or because the image has no bash or an older glibc.
---

| Problem | Go to |
|---|---|
| `the system blocks user namespaces` | [Cannot create a user namespace](#cannot-create-a-user-namespace) |
| `GLIBC_… not found (required by …/faked)` | [A build fails with a GLIBC error](#a-build-fails-with-a-glibc-error) |
| An Alpine image does not work | [Alpine images](#alpine-images) |

## Cannot create a user namespace

A user namespace is a feature of the Linux kernel that lets a normal user run a container without root. When the system blocks it, no container starts:

```text wrap
[CNT✗] the system blocks user namespaces for /opt/condatainer/libexec/bin/apptainer.
  An administrator can add it to the AppArmor allowlist, or disable the restriction with kernel.apparmor_restrict_unprivileged_userns=0
```

The first line names the Apptainer that was blocked. Apptainer is the program that runs the containers, and CondaTainer comes with its own. The last line tells you the cause:

| The message ends with | Go to |
|---|---|
| `kernel.apparmor_restrict_unprivileged_userns=0` | [Ubuntu 24.04 and later](#ubuntu-2404-and-later) |
| anything else | [Other causes](#other-causes) |

### Ubuntu 24.04 and later

Ubuntu lets only the programs it knows create a user namespace. AppArmor, its security system, keeps the list, and the Apptainer that comes with CondaTainer is not on it.

**If you have `sudo`,** for example on your own workstation, choose one of these:

- [Install the Apptainer package](#install-the-apptainer-package), which is already allowed.
- [Allow CondaTainer's Apptainer](#allow-condatainers-apptainer) with an AppArmor profile.
- [Turn the restriction off](#turn-the-restriction-off) for all programs on the machine.

**If you do not have `sudo`,** for example on a cluster:

- The message may name another Apptainer that works on this machine. Run the command that it shows:

  ```text wrap
  Use the host apptainer instead: condatainer config set host_apptainer /usr/bin/apptainer
  ```

- Otherwise, send the whole message to the administrators, with a link to this page.

#### Install the Apptainer package

```bash
sudo add-apt-repository -y ppa:apptainer/ppa
sudo apt update
sudo apt install -y apptainer

condatainer config set host_apptainer /usr/bin/apptainer -l user
```

- The last command makes CondaTainer use this Apptainer instead of its own.
- To go back, run `condatainer config remove host_apptainer -l user`.
- An Apptainer that you installed earlier works too, if it is version 1.4 or newer. `apptainer --version` shows the version.

#### Allow CondaTainer's Apptainer

An AppArmor profile is a file that says what a program may do. Write one for the Apptainer in the message, then load it:

```bash
sudo tee /etc/apparmor.d/condatainer-apptainer <<'EOT'
abi <abi/4.0>,
include <tunables/global>

profile condatainer-apptainer /opt/condatainer/libexec/{bin/apptainer,lib/apptainer/bin/starter} flags=(unconfined) {
  userns,

  include if exists <local/condatainer-apptainer>
}
EOT
sudo apparmor_parser -r /etc/apparmor.d/condatainer-apptainer
```

- Replace `/opt/condatainer/libexec` with the folder in your message. Write the real path, with no symbolic links: `realpath <folder>` prints it.
- Keep `flags=(unconfined)`. Without it, Apptainer does not start.
- The profile stays after a reboot and after `condatainer update --libexec`.
- Only this Apptainer and the programs it starts are allowed. The restriction stays on for all others.

#### Turn the restriction off

```bash
# Until the next reboot
sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0

# Also after a reboot
echo 'kernel.apparmor_restrict_unprivileged_userns=0' | sudo tee /etc/sysctl.d/60-userns.conf
```

This lifts the restriction for every program on the machine.

### Other causes

Find the end of your message in the table. If you have `sudo`, run the command. Otherwise, send the message and the command to the administrators.

| The message ends with | Cause | Command |
|---|---|---|
| `raise user.max_user_namespaces above 0` | The system allows 0 user namespaces. | `sudo sysctl -w user.max_user_namespaces=15000` |
| `set kernel.unprivileged_userns_clone=1` | Only root may create one. | `sudo sysctl -w kernel.unprivileged_userns_clone=1` |
| `allow unprivileged user namespaces` | Another limit, such as SELinux, or the container that you are in. | Depends on the limit |

These commands last until the next reboot. To keep the setting, write it to a file in `/etc/sysctl.d/`, as in [Turn the restriction off](#turn-the-restriction-off).

## A build fails with a GLIBC error

```text wrap
/.singularity.d/libs/faked: /lib/x86_64-linux-gnu/libc.so.6: version `GLIBC_2.38' not found (required by /.singularity.d/libs/faked)
fakeroot: error while starting the `faked' daemon.
```

A build from a definition file (`.def`) uses `fakeroot`, a tool that lets the build act as root. Here the build took the `fakeroot` of your system, which is too new for the image. CondaTainer has one that works with older images too. Install it, then build again:

```bash
condatainer update --libexec
```

## Alpine images

An image based on Alpine Linux stops with one of these messages:

```text wrap
[CNT✗] this base provides no /bin/bash; every build runs inside the base and needs it
```

```text wrap
/.singularity.d/libs/faked: not found
fakeroot: error while starting the `faked' daemon.
```

CondaTainer needs bash and glibc, the C library of most Linux systems. Alpine has neither by default, and programs from Conda cannot run in it. Use another image, such as one based on Debian or RHEL.
