---
title: Layers and Store
description: Understand where CondaTainer stores overlays across user, group, and site levels, and how the store manages multiple builds of the same name.
---

CondaTainer stores overlays across multiple hierarchical directories called **layers**. This structure allows personal, lab-wide, and cluster-wide installations to share overlays without duplicating files. 

When a package has multiple distinct builds (for example, two builds of `samtools/1.22` made at different times), CondaTainer can keep them side-by-side using a dedicated sub-directory called the **store**.

## Layers

A layer is a filesystem directory where overlays reside. CondaTainer recognizes three layers:

| Layer | Flag (`-l`) | Location | Description |
|---|---|---|---|
| **user** | `u` or `user` | `$SCRATCH/condatainer` when `$SCRATCH` is set and writable, <br/> else `~/.local/share/condatainer` <br/> (or `$XDG_DATA_HOME/condatainer`) | Personal directory. |
| **extra-root** | `e` or `extra-root` | Specified by `$CNT_EXTRA_ROOT` | Shared group. |
| **cnt-root** | `r` or `cnt-root` | Primary install dir (or `$CNT_ROOT`) | Central installation directory. |

To inspect your currently active layers and see where new builds will be saved:

```bash
condatainer config paths
```

### Layer Resolution Order

CondaTainer resolves read and write operations using two complementary rules:

1. **Commands search nearest first (Lookup):**
   When looking for an overlay to execute (`condatainer exec`), CondaTainer checks layers in order:
   `user` → `extra-root` → `cnt-root`
   The nearest copy found is used. This allows a personal overlay to shadow a shared one.

2. **Builds target furthest first (Sharing):**
   When building a new overlay with `condatainer create`, CondaTainer writes to the first *writable* layer in this order:
   `extra-root` → `cnt-root` → `user`
   This allows overlays to be shared between users in a group or site, avoiding redundant builds.

### Targeting Specific Layers

You can explicitly override the target layer with `-l`:

```bash
condatainer create -l user samtools/1.22  # Build into your personal directory
condatainer list -l extra-root            # List overlays in the group directory
condatainer remove -l user samtools/1.22  # Remove only your personal copy
```

Without `-l`, `create` skips an overlay that is installed in any layer. With `-l`, only that layer counts, so you can keep your own copy of a shared overlay.

Each layer also has its own config file. See [Choose the layer](config.md#choose-the-layer).

### Common Deployment Scenarios

| Setup | Active Layers | Build Behavior |
|---|---|---|
| **Personal** | `cnt-root` is your own install. | Builds directly into the installation directory. |
| **Group** | One shared directory: group install (`cnt-root`) or `$CNT_EXTRA_ROOT` over a site install. | Builds into the shared group directory for all members. |
| **Site** | Central read-only `cnt-root` by HPC admin. Users have `user`, groups have `extra-root`. | Builds into group's `extra-root` or the user's `user` layer. |

- **Personal:** Installed into your personal directory. Builds go directly into your installation directory.
- **Group:** A shared group directory (such as a lab directory). Software is built once by any team member and immediately accessible by everyone. (See [Group install](../deployment/group_install.md)).
- **Site:** A cluster-wide read-only installation provided by administrators. Users or groups layer their own directories on top. (See [Site install](../deployment/site_install.md)).

## The Store

### Why the Store Exists

In each layer, one build has the **plain name**, such as `samtools/1.22`. It is the default build of that name in the layer.

However, building the same recipe at a later date may resolve newer sub-dependencies or updated source files. Even though the package name is unchanged, the new build has a different [Identity](identity.md).

The **store** keeps other builds of the name beside the default one. It is a `store/` sub-directory of the layer, where each build is filed as `name@identity`.

A build goes into the store when:
- You build it with `condatainer create --store`, or add a file with `condatainer store add`.
- You make another build the default with `condatainer store use`. The old default moves into the store.
- You update an overlay while a container is using it. See [Updating an Overlay](#updating-an-overlay).
- `condatainer project restore` needs a build whose plain name is already taken by another one.

Commands that take a plain name, such as `condatainer exec -o samtools/1.22`, use the default build. A [project](project.mdx) pins one build by its identity. By default, it also accepts an equivalent build. See [Exact or equivalent builds](project-details.mdx#exact-or-equivalent-builds).

### Managing Store Entries

List the builds of every layer, or search them:

```bash
condatainer store list               # List every installed build by layer
condatainer store list star          # Search by part of a name, as in condatainer list
condatainer store list -l user       # Only one layer

# Only builds of a full name with this equiv value
condatainer store list star/2.7.11b --equiv 21ebd057
```

Each line has the build's address, a mark, and the start of its equivalence key. Builds of a name with the same `equiv` value can stand in for each other (see [Identity and Equivalence](identity.md)).

The mark says which build it is:

| Mark | Meaning |
|---|---|
| None | The build that the plain name resolves to. |
| `(store)` | A build in the store. |
| `(shadowed)` | A plain-name build that a nearer layer overrides. |

In an address, you can shorten the identity to its first characters, such as `star/2.7.11b@9f2c1ab`, as long as they match only one build.

#### Store Commands

These commands work on one build. `use`, `add` and `remove` change files, so they always need a layer (`-l`):

```bash
# Make a build the default for its plain name in your user layer
condatainer store use star/2.7.11b@9f2c1ab -l user

# Print the file path of a specific build
condatainer store path star/2.7.11b@9f2c1ab

# Copy an overlay file into the store, under the name and identity inside it
condatainer store add ./star-2.7.11b.sqf -l user

# Delete a specific build from the store
condatainer store remove star/2.7.11b@9f2c1ab -l user

# Check that store builds match their identities
condatainer store validate                       # Every build in the store
condatainer store validate star/2.7.11b@9f2c1ab  # One build
condatainer store validate --payload             # Also check the files inside, which is slower
```

Each layer has its own default build for a plain name. `store use` changes the default only in the layer you name, and the build must already be in that layer. If a nearer layer has its own build of that name, you still get the nearer one.

### Updating an Overlay

Rebuild an overlay that is already installed:

```bash
condatainer create --update ubuntu24/base
```

The overlay is rebuilt in the layer it is in. If several layers have the overlay, the copy found first is rebuilt. If you cannot write to that layer, the new build goes to the layer a new overlay would. Use `-l` to choose the layer.

The new build takes the plain name. What happens to the old build depends on whether a container is using it:

| Old build | Result |
|---|---|
| Not in use | It is deleted. |
| In use | It moves into the store. Running containers keep working with it. |
| In use, and the new build has the same identity | The update is refused. |
| Write-protected | The update is refused. |

To always keep the old build, build the new one into the store, then give it the plain name:

```bash
condatainer create --store -l user ubuntu24/base
condatainer store list ubuntu24/base                    # Find the identity of the new build
condatainer store use ubuntu24/base@<identity> -l user  # The old build moves into the store
```

### Cleaning Up Unused Builds (Garbage Collection)

Over time, obsolete builds in the store can consume disk space. Clean them up using `condatainer store gc`:

```bash
# List the builds in the store, and why each can be deleted or is kept
condatainer store gc

# Delete them from your personal layer, after asking
condatainer store gc -l user

# Keep builds used in the last 60 days
condatainer store gc -l user --grace 60
```

**What can be deleted:**

- `gc` only looks at the store. It never deletes the default build of a name.
- A build can be deleted once nobody has read or changed it for the grace period. That is 30 days unless you set `store_gc_grace` in the [config](config.md) or use `--grace`.
- `gc` deletes only from the layer you name with `-l`.

**What is always kept:**

- **In use:** A build that a container is using.
- **Write-protected:** A build whose write permission was removed with `chmod a-w`. `condatainer store remove` keeps it too.
- **Unverified:** A file that CondaTainer cannot read or match to its identity is kept, with a warning. Delete it with `condatainer store remove`, which asks first.

A project lock does not protect a build. If `gc` deleted one that a project pins, run `condatainer project restore` to install it again.
