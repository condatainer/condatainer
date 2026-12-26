---
title: Site Install with Modules
description: Deploy CondaTainer cluster-wide as an Lmod or Environment Modules module.
---

On HPC clusters that use an environment module system (such as **Lmod** or **Environment Modules**), CondaTainer can be deployed as a module. Users then load the environment using `module load condatainer`. For an install without modules, see [Site Install](site_install.md).

## Architecture Overview

CondaTainer and its toolchain, called `libexec`, are installed side by side by version. The toolchain is Apptainer with the tools it uses, and Micromamba. All versions share one directory for overlays and settings:

| Directory | Scope | Purpose |
|---|---|---|
| `/apps/condatainer/<version>/` | One per CondaTainer version | Contains `bin/condatainer`. |
| `/apps/condatainer-libexec/<libexec-version>/` | One per toolchain version | Contains Apptainer, Micromamba and the other tools. |
| `/shared/condatainer/` | Shared by all versions | Central [`cnt-root`](../guides/layers.md) storage and config. |

- Each CondaTainer version has a modulefile, which names the toolchain version it uses. Several can name the same one.
- A version folder stays as it was installed. Another version gets its own folder, and its own modulefile.
- Users choose a version with `module load condatainer/<version>`. All versions use the same overlays.

## 1. Install a CondaTainer Version

As the maintaining account, download the version into its own folder:

```bash
curl -fsSL https://install.condatainer.org | bash -s -- \
  -p /apps/condatainer/<version> --version <version> --download-only
```

## 2. Install a Toolchain Version

A toolchain is named by its Apptainer version, such as `1.6.1`. The [condatainer/libexec](https://github.com/condatainer/libexec/releases) releases list them.

Download one into its own folder, from a host with network access:

```bash
CNT_LIBEXEC=/apps/condatainer-libexec/<libexec-version> \
  /apps/condatainer/<version>/bin/condatainer update --libexec apptainer@<libexec-version> micromamba
```

Without network access on that host, download two files elsewhere and copy them over. Their names depend on the CPU, which `uname -m` prints:

| CPU | From [condatainer/libexec](https://github.com/condatainer/libexec/releases) | From [micromamba-releases](https://github.com/mamba-org/micromamba-releases/releases) |
|---|---|---|
| `x86_64` | `libexec-<libexec-version>-linux-x86_64.tar.gz` | `micromamba-linux-64` |
| `aarch64` | `libexec-<libexec-version>-linux-aarch64.tar.gz` | `micromamba-linux-aarch64` |

Then put them in the version's folder:

```bash
mkdir -p /apps/condatainer-libexec/<libexec-version>
tar -xzf <libexec-file> -C /apps/condatainer-libexec/<libexec-version>
install -m 755 <micromamba-file> /apps/condatainer-libexec/<libexec-version>/bin/micromamba
```

## 3. Create the Shared Install Directory

Create the shared directory once. Every version uses it:

```bash
mkdir -p /shared/condatainer
```

Regular users only need read and execute permissions here; write access is reserved for the software maintaining account.

## 4. Write the Modulefile

Write one modulefile for each CondaTainer version. It sets:

| Variable | Description |
|---|---|
| `PATH` | Prepends `/apps/condatainer/<version>/bin`. |
| `CNT_ROOT` | Points to the shared install directory. |
| `CNT_LIBEXEC` | Points to the toolchain, `/apps/condatainer-libexec/<libexec-version>`. |
| `CNT_CONFIG_HOST_APPTAINER` | *(Optional)* Full path to the host `apptainer` (1.4 or newer), used instead of the toolchain's. |

### Modulefile Templates

Choose the syntax matching the cluster's module system:

**Lmod (Lua)**

```lua title="<modulepath>/condatainer/<version>.lua"
-- CondaTainer modulefile
local version = "<version>"
local libexec = "<libexec-version>"

prepend_path("PATH", pathJoin("/apps/condatainer", version, "bin"))
setenv("CNT_ROOT", "/shared/condatainer")
setenv("CNT_LIBEXEC", pathJoin("/apps/condatainer-libexec", libexec))

-- Optional: Use the site's native Apptainer
-- setenv("CNT_CONFIG_HOST_APPTAINER", "/apps/apptainer/1.4.5/bin/apptainer")
-- depends_on("apptainer/1.4.5")
```

**Environment Modules (Tcl)**

```tcl title="<modulepath>/condatainer/<version>"
#%Module1.0
## CondaTainer modulefile
set version "<version>"
set libexec "<libexec-version>"

prepend-path PATH "/apps/condatainer/$version/bin"
setenv CNT_ROOT "/shared/condatainer"
setenv CNT_LIBEXEC "/apps/condatainer-libexec/$libexec"

## Optional: Use the site's native Apptainer
# setenv CNT_CONFIG_HOST_APPTAINER "/apps/apptainer/1.4.5/bin/apptainer"
# module load apptainer/1.4.5
```

### Using the Host Apptainer

CondaTainer uses one of two Apptainer binaries:
1. **Toolchain Apptainer (`libexec`):** The unprivileged internal binary. It is used when `host_apptainer` is unset.
2. **Host Apptainer (`host_apptainer`):** The system or module binary. When set, it runs containers and builds `.def` files outside a container. It must be Apptainer 1.4 or newer, because older versions cannot mount CondaTainer's images.

If the site provides an Apptainer module with specific optimizations, site bind paths, or setuid helpers, set `CNT_CONFIG_HOST_APPTAINER` to point to that binary, and declare a module dependency (`depends_on` in Lmod or `module load` in Tcl) to ensure its environment is active.

## 5. Initialize Site Configuration

As the maintaining account, load the module and initialize the site configuration in the shared directory. This is needed once, for all versions:

```bash
module load condatainer
condatainer config init -l r
```

The `-l r` (or `-l cnt-root`) flag ensures changes write to `/shared/condatainer/config.yaml`. `config init` saves the `default_distro` that the recipe sources name. It also shows the scheduler it finds.

Change them, or set other cluster-wide defaults, as needed:

```bash
condatainer config set default_distro ubuntu24 -l r
```
