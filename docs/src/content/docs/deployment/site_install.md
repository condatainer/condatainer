---
title: Site Install
description: Install CondaTainer once for all users of a cluster.
---

In a **site install**, an administrator installs CondaTainer once for a whole cluster. Every user can use the shared overlays, and builds their own into a personal folder.

To offer CondaTainer as a module, with Lmod or Environment Modules, see [Site Install with Modules](site_modules.mdx) instead.

## Before you start

- The login and compute nodes must meet the [prerequisites](../get_started/installation.md#prerequisites) of a personal install.
- Pick a folder that all of these nodes can read. This page uses `/opt/condatainer`.
- **Ubuntu 24.04 and later** stop Apptainer from starting containers, unless an AppArmor profile allows it. Add the profile on every node that runs containers. See [Allow CondaTainer's Apptainer](../troubleshooting/running.md#allow-condatainers-apptainer).

## 1. Run the installer

Use an account that can write to the folder, such as the one that maintains the cluster's software:

```bash
umask 022
curl -fsSL https://install.condatainer.org | bash -s -- -p /opt/condatainer --no-shell
```

- `umask 022` lets users read new files but not change them. It lasts until the shell is closed, so run it again in each new shell before a build, an update or a change of settings.
- `--no-shell` leaves the shell setup of this account alone. The next step makes the command available to everyone.

## 2. Make the command available

On every login and compute node, link the command into a folder that is on every user's `PATH`, and add tab completion for Bash:

```bash
sudo ln -s /opt/condatainer/bin/condatainer /usr/local/bin/condatainer
condatainer shell completion bash | sudo tee /etc/bash_completion.d/condatainer > /dev/null
```

Or add the folder to the `PATH` of every user:

```bash title="/etc/profile.d/condatainer.sh"
export PATH="/opt/condatainer/bin:$PATH"
```

## 3. Change the settings for everyone

`-l cnt-root` writes to the settings of the site:

```bash
condatainer config set bind /data/shared -l cnt-root  # Open this folder in every container
condatainer config list --origin                      # Every setting, and where it comes from
```

Users can also have a [configuration](../guides/config.md) of their own. Their `bind` folders are added to those of the site. For most other settings, their own value is used instead.

## 4. Add shared overlays

What this account builds goes into the install folder, where every user can use it:

```bash
condatainer create ubuntu24/base
condatainer create salmon/2.7.0
```

To check, run this from an account that cannot write to the install folder:

```bash
condatainer config paths
condatainer list
```

`list` shows the shared overlays. Under `Images` in `config paths`, `target` marks the personal folder, where the user's own overlays go.

## Let groups share their own folder

A group can have a shared folder of its own on top of the site install. Its members then share overlays without asking the administrator. The group does this itself, so send these steps to groups that ask for it.

One member makes the folder:

```bash
mkdir -p /path/to/group/condatainer
chgrp <group> /path/to/group/condatainer
chmod 2775 /path/to/group/condatainer  # The group can write, and new files belong to it
```

Each member adds this line to their `~/.bashrc` or `~/.zshrc`:

```bash
export CNT_EXTRA_ROOT=/path/to/group/condatainer
```

If the site has a [site server](site_server.mdx), see [What to tell users](site_server.mdx#what-to-tell-users) for where this line must go.

New overlays of the members now go to the group's folder.

## Where overlays go

Each folder of overlays is called a layer:

| Layer | Folder | Who can write |
|---|---|---|
| `user` | A personal folder | The user |
| `extra-root` | The group's folder, if there is one | The members of the group |
| `cnt-root` | The site install | The administrator |

When an overlay is in several layers, the first one in the table is used. See [Layers and Store](../guides/layers.mdx) for more.

## Update

```bash
umask 022
condatainer self-update       # CondaTainer
condatainer update --libexec  # Apptainer and the other tools it downloads
```

Both updates are safe while jobs are running. What is already running keeps the old version, and anything started later uses the new one. Two rare cases can fail:

- **A user's command or job that starts at the moment the files are replaced** may fail. This takes about a second or less, and the same command works right after.
- **A user's job that runs through two updates** may fail, because each update keeps only the version it replaces and deletes the one before. To avoid this, leave more time between two updates than the longest time limit for a job.
