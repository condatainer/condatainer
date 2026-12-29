---
title: Configuration
description: See and change CondaTainer settings, set lists of values, choose which layer to write, and override a setting with an environment variable.
---

A **setting** is a named value that changes how CondaTainer behaves, such as `build.ncpu` (the CPUs a build job asks for) or `bind` (host directories added to every container). Settings are saved in **config files**, one per [layer](layers.mdx#layers). The [Configuration Reference](../reference/config.md) lists every setting, what it accepts and its default.

## See and change a setting

```bash
condatainer config init               # Create a config file with the default distro
condatainer config list               # Every setting and its current value
condatainer config get build.ncpu     # One setting
condatainer config help build.ncpu    # What it does, what it accepts, its default
condatainer config set build.ncpu 8   # Change it
condatainer config remove build.ncpu  # Go back to a lower layer's value or the default
```

- `config init -l <layer>` creates the file of a specific [layer](#choose-the-layer). In a file that exists, `config init` only adds what is missing.
- `config list --origin` tags each value with the layer or environment variable that sets it, or `[default]`.
- `config set` prints the value it replaced, and warns when another layer or an environment variable still decides the value.
- `default_distro` is the Linux system your containers run on, such as `ubuntu24`. If it is not set, the first command that needs it saves the one your [recipe sources](#recipe-sources) name.
- A time or memory setting, such as `scheduler.time` or `scheduler.mem`, takes the forms in [Memory and Time Values](scheduler.mdx#memory-and-time-values). It is saved with its unit: `config set scheduler.time 4` saves `4h`.

## Choose the layer

Each layer has its own file:

| Layer | Config file | Applies to |
|---|---|---|
| `user` | `~/.config/condatainer/config.yaml` | You |
| `extra-root` | `$CNT_EXTRA_ROOT/config.yaml` | A lab group |
| `cnt-root` | `config.yaml` in the install directory | Everyone who uses the install |

When two files set the same setting, `user` wins over `extra-root`, and `extra-root` over `cnt-root`. `condatainer config paths` shows the files on your system.

```bash
condatainer config set default_distro ubuntu24 -l cnt-root
condatainer config get build.ncpu -l user
```

- With `-l`, the command reads or writes that layer's file.
- Without `-l`, a change goes to the first of these files that exists: `user`, `extra-root`, `cnt-root`. If none exists, your `user` file is created.
- Without `-l`, a file you cannot write is skipped and the change goes to your `user` file, with a warning.

## Lists of values

Some settings hold a list, such as `bind` or `channels`. `config help <key>` says when a setting takes a list.

```bash
condatainer config set bind /data/ref:/ref:ro /scratch/shared   # Replace the whole list
condatainer config append bind /data/extra                      # Add a value at the end
condatainer config prepend channels nvidia                     # Add a value at the front
condatainer config remove bind /data/extra                      # Remove a value
condatainer config remove bind                                  # Remove the whole list
```

**Change a list**

- `append` and `prepend` add one value per command, and move a value that is already in the list.
- Values from lower layers or the default are kept. After the `prepend` above, `channels` holds `nvidia` and the default channels.
- `remove` takes one value at a time.
- `--bind` on `exec`, `e` and `run` adds to the `bind` list for that command. A `bind` value has the same `HOST[:CONTAINER[:ro|rw]]` form as `--bind` (see [Useful flags](overlays.md#useful-flags)).

**How layers combine**

- Each list setting either **merges** its layers or **replaces**. `config help <key>` shows which, on the `Layers:` line, and so does the [Configuration Reference](../reference/config.md).
- A merged list adds up the lists of all layers, in layer order: the values of `user` first, then `extra-root`, then `cnt-root`. A value that several layers list appears once, where the highest of those layers puts it.
- A replaced list takes the highest layer that sets it, and the other layers' values are ignored.

## Recipe sources

A **recipe source** is a collection of recipes, given as a URL or a directory, that `create` and `search` read. The list of sources is the `sources` setting, kept in each layer's config file. Change it with `config source`:

```bash
# Every source in search order, with its layer
condatainer config source list

# Add one to user layer
condatainer config source add lab /shared/lab/recipes -l user

# Remove one from user layer
condatainer config source remove lab -l user
```

- `config source` is the only way to change the list. `config set` and environment variables do not work for it.
- To change the URL of a source, run `config source add` again with the same name.

The sources of all layers are combined. When a recipe name is in more than one source, the first match wins. Two orders decide which source comes first:

- **Between layers:** `user`, then `extra-root`, then `cnt-root`. The public `cnt` source comes after all of them, unless a layer lists it.
- **Within a layer:** the order of that layer's list. A source you add goes last in its layer.

To change the order within a layer:

```bash
# Put a source first in its layer
condatainer config source add lab /shared/lab/recipes -l user --first

# Move a source before another one in the same layer
condatainer config source move lab --before site -l user
```

To write your own recipes, see [Custom Build Recipe](../advanced/custom_recipe.mdx). To share them through a source, see [Custom Recipe Source](../advanced/custom_source.mdx).

## Override with an environment variable

An **environment variable** is a named value your shell passes to the programs it starts. Each setting has one: `CNT_CONFIG_` followed by the setting name in capitals, with `.` written as `_`. `config help <key>` shows the name, and so does the [Configuration Reference](../reference/config.md).

```bash
CNT_CONFIG_BUILD_NCPU=8 condatainer create samtools/1.22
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
