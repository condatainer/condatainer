---
title: Configuration
description: See and change CondaTainer settings, find the ones worth changing, set lists of values, choose which layer to write, and override a setting with an environment variable.
---

A **setting** is a named value that changes how CondaTainer behaves, such as `build.ncpu` (the CPUs a build job asks for) or `bind` (host directories added to every container). Settings are saved in **config files**, one per [layer](layers.mdx#layers): for one person, for a group, or for everyone who uses the install. The [Configuration Reference](../reference/config.md) lists every setting, what it accepts and its default.

## See and change a setting

```bash
condatainer config list                       # Every setting and its current value
condatainer config get build.ncpu             # One setting
condatainer config help build.ncpu            # What it does, what it accepts, its default
condatainer config set build.ncpu 8 -l user   # Change it for yourself
condatainer config remove build.ncpu -l user  # Go back to the group's value or the default
```

- `-l user` writes your own config file. For a shared file, see [Choose the layer](#choose-the-layer).
- `config list --origin` shows where each value comes from: a layer, an environment variable, or `[default]`.
- `config set` and `config remove` print the old value, so you can set it again.
- `config set` warns when another layer or an environment variable still decides the value.

## Settings worth changing

Every setting has a default. These are worth a look when a cluster has its own rules, or when jobs need more than the default:

| To choose | Setting | Example |
|---|---|---|
| The account that jobs are charged to | [`scheduler.account`](../reference/config.md#scheduleraccount) | `mygroup` |
| The partition or queue of jobs | [`scheduler.partition`](../reference/config.md#schedulerpartition) | `cpu` |
| Memory, when a script sets none | [`scheduler.mem`](../reference/config.md#schedulermem) | `8G` |
| Time limit, when a script sets none | [`scheduler.time`](../reference/config.md#schedulertime) | `12h` |
| CPUs of a build job | [`build.ncpu`](../reference/config.md#buildncpu) | `8` |
| Memory of a build job | [`build.mem`](../reference/config.md#buildmem) | `16G` |
| Folders that every container can see | [`bind`](../reference/config.md#bind) | `/data/ref` |
| Conda channels to install from | [`channels`](../reference/config.md#channels) | `nvidia` |

- The partition, account, memory and time of one script are set in the script. See [Common job settings](scheduler.mdx#common-job-settings).
- Build jobs use the account and partition of `scheduler.account` and `scheduler.partition`. To give them their own, set `build.account` and `build.partition`.
- Time and memory take the forms in [Memory and Time Values](scheduler.mdx#memory-and-time-values).
- `channels` are where [Conda packages](overlays.md#conda-packages) come from.
- `bind` and `channels` hold a [list](#lists-of-values). Add to it with `config append` or `config prepend`, since `config set` replaces the whole list.
- `default_distro` is the Linux system that containers run on, such as `ubuntu24`. If it is not set, the first command that needs it saves the one that the [recipe sources](#recipe-sources) name.

Other pages explain the settings of their own topic:

- [Delete unused builds](layers.mdx#delete-unused-builds): `store_gc_grace`
- [Helper](helper.mdx): `helper.history_limit` and `server.token_days`
- [Host Run](host-run.md): `host_run.launch` and `host_run.on`
- [Per-job proxy](proxy.mdx#per-job-proxy): `scheduler.proxy_per_job`

## Choose the layer

Each [layer](layers.mdx#layers) has its own file:

| Layer | Config file | Applies to |
|---|---|---|
| `user` | `~/.config/condatainer/config.yaml` | One person |
| `extra-root` | `$CNT_EXTRA_ROOT/config.yaml` | A group |
| `cnt-root` | `config.yaml` in the install folder or `$CNT_ROOT` | Everyone who uses the install |

When two files set the same setting, `user` wins over `extra-root`, and `extra-root` over `cnt-root`. `condatainer config paths` shows the files on your system.

```bash
condatainer config set scheduler.account mygroup -l cnt-root   # For everyone
condatainer config set scheduler.partition gpu -l user         # Only for you
condatainer config get scheduler.partition -l cnt-root         # The value in one file
```

Without `-l`, a change goes to the first of these files that exists: `user`, `extra-root`, `cnt-root`. In a [group install](../deployment/group_install.mdx) that you can write to, that can be the group's file, and the change is then for everyone. Give `-l user` to keep it to yourself.

To start a config file with the default Linux system in it, use `config init`:

```bash
condatainer config init            # In cnt-root if you can write there, else in user
condatainer config init -l user
```

In a file that exists, `config init` only adds what is missing.

## Lists of values

Some settings hold a list, such as `bind` or `channels`. `config help <key>` says when a setting takes a list.

```bash
condatainer config set bind /data/ref:/ref:ro /scratch/shared   # Replace the whole list
condatainer config append bind /data/extra                      # Add a value at the end
condatainer config prepend channels nvidia                      # Add a value at the front
condatainer config remove bind /data/extra                      # Remove a value
condatainer config remove bind                                  # Remove the whole list
```

- `append` and `prepend` add one value per command, and move a value that is already in the list.
- A `bind` value has the same `HOST[:CONTAINER[:ro|rw]]` form as the `--bind` flag (see [Useful flags](overlays.md#useful-flags)). The flag adds to the list for one command.

When several layers set the same list:

- **`channels`:** only the nearest list is used. `append` and `prepend` first copy the current channels into the layer they write, so later changes in the group's file no longer reach a person who has their own list.
- **Every other list, such as `bind`:** the lists of all layers are added together, `user` first, then `extra-root`, then `cnt-root`.

## Recipe sources

A **recipe source** is a collection of recipes, given as a URL or a directory, that `create` and `search` read. The public source, `cnt`, is there from the start. The list has its own commands:

```bash
condatainer config source list                                   # Every source in search order
condatainer config source add mygroup /shared/recipes -l user    # Add one
condatainer config source remove mygroup -l user                 # Remove one
```

When a recipe name is in more than one source, the first source in the list wins. To change the order, or to make a source of your own, see [Custom Recipe Source](../advanced/custom_source.mdx#search-order-and-layers).

## Override with an environment variable

An **environment variable** is a named value your shell passes to the programs it starts. Each setting has one: `CNT_CONFIG_` followed by the setting name in capitals, with `.` written as `_`. `config help <key>` shows the name, and so does the [Configuration Reference](../reference/config.md).

```bash
CNT_CONFIG_BUILD_NCPU=8 condatainer create salmon/2.7.0
export CNT_CONFIG_BIND="/data/reference:/ref:ro|/scratch/shared"
```

- An environment variable overrides all config files.
- Separate the values of a list with `|`.

## Check for mistakes

`config check` finds mistakes in the config files and in the `CNT_CONFIG_*` variables, such as a misspelled setting:

```text
$ condatainer config check
/home/you/.config/condatainer/config.yaml:2: unknown key "build.ncpus"
/home/you/.config/condatainer/config.yaml:3: build.mem: "lots" is not a size: use 16 (GiB), 1.5G or 512M
[CNT✗] 2 problems found
```

- Each line gives the file, the line number and the mistake.
- Other commands ignore a misspelled setting without a message.
- They also ignore a wrong value, or a whole file that cannot be read, but with a warning.
