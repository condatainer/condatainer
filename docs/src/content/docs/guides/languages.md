---
title: Languages and Common Cases
description: Install packages for Python, PyTorch, R, Go, Rust, Node.js and other languages, and fix a missing compiler or library.
---

## Before you start

Most languages here use an [environment overlay](environments.md), the writable file `env.img` that holds your packages. Create one in your project folder, and open it:

```bash
condatainer overlay create
condatainer e
```

`mm` in the examples installs Conda packages inside it.

## The `env.img.env` file

Some languages must be told to put their packages into `env.img`. You do that with a variable in `env.img.env`, a text file that you create next to `env.img`:

```
project/
├── env.img       # Your packages
└── env.img.env   # Your variables
```

Write one `NAME=value` on each line. Then leave the container and run `condatainer e` again, because the file is read only when the container starts. In the [dashboard](helper.mdx#use-the-dashboard), the pencil next to **Variables** opens the same file.

For comments, quotes and the other rules, see [Set environment variables](environments.md#set-environment-variables).

## Keep to one Linux system

`r/4.4.3` and `build-essential` are [OS overlays](concept.mdx): each holds programs and libraries of one Linux system. Its full name starts with that system: `ubuntu24/r/4.4.3` is for Ubuntu 24.04. When you leave the system out, as in `r/4.4.3`, you get the one for your default system:

```bash
condatainer config get default_distro   # Such as ubuntu24
```

The examples on this page use Ubuntu 24.04. If your default is another system, use that one in their `From:` lines.

Do not load OS overlays of two systems together. With one from Ubuntu 22.04 on top of `ubuntu24/r/4.4.3`, for example, R does not start. CondaTainer warns you, and R says what is missing:

```text
[CNT!] jammy.sqf is Ubuntu 22.04, but ubuntu24/r/4.4.3 is Ubuntu 24.04. Programs may not start.
...
libc.so.6: version `GLIBC_2.38' not found
```

So choose one of these:

- **Take everything from Conda.** Conda packages bring their own libraries, so the system hardly matters. Install the compiler from Conda too, when you need one.
- **Combine overlays of the same system.** Use names with the same first part, and start your own from that system too.
- **Put everything in one overlay.** Write a [definition file](../advanced/custom_recipe.mdx#os-recipe) with all the system tools you need. It can start from any Linux, such as Rocky Linux or the image of a project.

The last two work with `env.img` for your own packages.

- **With a helper, use the system of the helper.** RStudio Server and the desktop, for example, run on your default system, so an OS overlay that you add to them must be for that system too.
- **Stay on that system.** A package that you compiled on one system may not start on another. After a change, install it again.

## Python

Install packages with `mm`. Use `pip` for a package that Conda does not have:

```bash
mm install python=3.12 pandas pip
pip install <package>
```

Python and `pip` skip the packages in your home directory (`~/.local`), so that your code also works for others. To use them anyway, add this to [`env.img.env`](#the-envimgenv-file), then open the container again:

```bash title="env.img.env"
PYTHONNOUSERSITE=
```

### PyTorch

PyTorch is large and needs the right CUDA libraries for the GPU, so give it an overlay of its own instead of `env.img`.

**From its own image.** PyTorch publishes an image with Python and CUDA. Write a [definition file](overlays.md#from-a-definition-file-or-a-docker-image) that starts from it and adds your packages:

```bash title="pytorch.def"
#DESC: PyTorch with Lightning
#ENV: PYTHONNOUSERSITE value=1

Bootstrap: docker
From: pytorch/pytorch:2.16.0-cuda13.2-cudnn9-runtime

%post
    pip install --no-cache-dir --break-system-packages lightning
```

[Docker Hub](https://hub.docker.com/r/pytorch/pytorch/tags) lists the other versions. `pip` needs `--break-system-packages` here, because this image uses the Python of Ubuntu.

```bash
condatainer create -f pytorch.def   # Creates pytorch.sqf, about 3 GB
condatainer exec -o ./pytorch.sqf python train.py
```

To add a package, add it to the `pip` line and build again with `create -u -f pytorch.def`.

**From Conda.** Use this when PyTorch goes with other Conda packages. Ask for `pytorch-gpu`, and give the newest CUDA version that the GPU node supports, which `nvidia-smi` shows on that node:

```bash
CONDA_OVERRIDE_CUDA=13.2 condatainer create -p ./torch python=3.12 pytorch-gpu scikit-learn
condatainer exec -o ./torch.sqf python train.py
```

Without `CONDA_OVERRIDE_CUDA`, Conda looks for a GPU on the machine where you build. A login node usually has none, and the package `pytorch` then installs a version that runs only on the CPU.

## R

Which R to use depends on the packages you need:

- **Conda has all of them**, as `r-<name>` or `bioconductor-<name>`: use [R from Conda](#r-from-conda). `mm search r-seurat` shows whether it has one.
- **Some come from GitHub**, or are not in Conda: use [R from an overlay](#r-from-an-overlay), and install them in R.

### R from an overlay

Create two overlays: R itself, and `r-build-essential`, which has the compilers and system libraries that CRAN and Bioconductor packages need:

```bash
condatainer create r/4.4.3 r-build-essential
```

Open R with them and your environment, and install packages:

```bash
condatainer e r/4.4.3 r-build-essential env.img -- R
```

```r
install.packages("pak")
pak::pak("tidyverse")                            # From CRAN or Bioconductor
pak::pak("chris-mcginnis-ucsf/DoubletFinder")    # From GitHub
```

The packages go into `env.img`, in a folder for each R version. R then skips the packages in your home directory.

To run a script, load the same overlays:

```bash
condatainer exec -o r/4.4.3 -o r-build-essential -o env.img Rscript src/script.R
```

:::tip
To install CRAN packages without compiling them, run this in R first. It loads [`p3m-repos.R`](https://github.com/condatainer/cnt/blob/main/assets/helpers/rstudio-server/p3m-repos.R), which points R at prebuilt packages that fit your R version:

```r
source("https://raw.githubusercontent.com/condatainer/cnt/main/assets/helpers/rstudio-server/p3m-repos.R")
```

It lasts for one R session. Keep `r-build-essential` loaded, because many prebuilt packages, such as `sf` and `igraph`, need its libraries.
:::

### R from Conda

Use `mm`, not `install.packages`, so that the packages stay compatible with each other. Most CRAN packages are named `r-<name>`, and Bioconductor packages `bioconductor-<name>`:

```bash
mm install r-base=4.4 r-tidyverse bioconductor-deseq2
mm pin add r-base=4.4   # Later installs keep R at 4.4.x
```

This R can also read packages from your home directory. To skip them, add this to [`env.img.env`](#the-envimgenv-file), then open the container again:

```bash title="env.img.env"
R_LIBS_USER=NULL
```

## Go

To keep the packages and programs in `env.img`, add this to [`env.img.env`](#the-envimgenv-file), then open the container again:

```bash title="env.img.env"
GOPATH=/cnt_pkg/go    ## Go packages
GOBIN=/cnt_env/bin    ## Programs from go install
```

Install Go, with `gcc` for packages that contain C code:

```bash
mm install go gcc
go build
```

A program that you build this way may not start on an older Linux. To build one that does:

- **Without C code:** run `CGO_ENABLED=0 go build`. The program then needs no system library.
- **With C code:** install `sysroot_linux-64=2.17` with `gcc`. The program then runs with glibc 2.17 or newer, the system library of CentOS 7.

## Rust

Use rustup when the project names its Rust version in `rust-toolchain.toml`, or when you switch between versions. Use Rust from Conda when one version is enough.

### Rust with rustup

To keep everything in `env.img`, add this to [`env.img.env`](#the-envimgenv-file), then open the container again:

```bash title="env.img.env"
RUSTUP_HOME=/cnt_pkg/rustup   ## Rust versions
CARGO_HOME=/cnt_env           ## cargo, and the programs it installs
```

Rust also needs a [compiler](#a-compiler), here from Conda:

```bash
mm install gcc gxx make pkg-config openssl
curl -sSf https://sh.rustup.rs | sh -s -- -y --no-modify-path --profile minimal
cargo build --release
```

`--profile minimal` leaves out the Rust documentation, which has more than 60,000 files. To add a tool such as `clippy`, run `rustup component add clippy`.

### Rust from Conda

To keep the programs from `cargo install` in `env.img`, add this to [`env.img.env`](#the-envimgenv-file), then open the container again:

```bash title="env.img.env"
CARGO_INSTALL_ROOT=/cnt_env   ## Programs from cargo install
```

Then install Rust:

```bash
mm install rust   # About 3.5 GB in env.img
```

## Node.js

To keep the packages from `npm install -g` in `env.img`, add this to [`env.img.env`](#the-envimgenv-file), then open the container again:

```bash title="env.img.env"
NPM_CONFIG_PREFIX=/cnt_env   ## Packages from npm install -g
```

Then install Node.js:

```bash
mm install nodejs
npm install -g <package>
```

## Other languages

- **Ruby** (`mm install ruby`): add `GEM_PATH=/cnt_env/share/rubygems` to [`env.img.env`](#the-envimgenv-file).
- **Perl** (`mm install perl`): needs no line.
- **Julia** (`mm install julia`): needs no line for its packages. It compiles them for the processor it runs on, so to use a frozen environment on nodes with other processors, add `JULIA_CPU_TARGET=generic` to [`env.img.env`](#the-envimgenv-file) before you install packages.

## When something is missing

### A compiler

A package that has to be compiled stops when there is no `gcc`. You can get one in two ways:

```bash
mm install gcc gxx make pkg-config        # From Conda, into env.img
```

```bash
condatainer create build-essential        # From Ubuntu, in an overlay of its own
condatainer e build-essential env.img
```

`build-essential` also has `cmake` and common libraries such as OpenSSL, and takes no space in `env.img`. Load it each time you compile.

For `r/4.4.3`, use `r-build-essential`, not the compiler from Conda.

### A library

A program can also stop because a library is missing. OpenCV, a Python package for images, does so after `pip install opencv-python`:

```text
ImportError: libGL.so.1: cannot open shared object file: No such file or directory
```

**From Conda.** Install the Conda package instead, which brings its libraries. Here that is `mm install opencv`.

**From Ubuntu.** Put the library in a small overlay, for the [same system](#keep-to-one-linux-system) as your other OS overlays. To find its package, search for the file name under "Search the contents of packages" on [packages.ubuntu.com](https://packages.ubuntu.com), with your distribution, such as `noble` for Ubuntu 24.04. Then write the packages in a definition file:

```bash title="my-libs.def"
Bootstrap: docker
From: ubuntu:24.04

%post
    apt-get update
    apt-get install -y libgl1 libglib2.0-0t64
```

Build it, and load it each time you use the program:

```bash
condatainer create -f my-libs.def   # Creates my-libs.sqf
condatainer exec -o ./my-libs.sqf -o env.img python src/segment.py
```

To add another library, add it to the last line and build again with `create -u -f my-libs.def`. For more about these files, see [OS recipe](../advanced/custom_recipe.mdx#os-recipe).

## Where packages go

Each kind of package has its own place in `env.img`:

| Packages | Place |
|---|---|
| Conda, `pip`, Node.js and Ruby | `/cnt_env` |
| Programs from `go install` and `cargo install` | `/cnt_env/bin` |
| R, with R from an overlay | `/cnt_pkg/R` |
| Go | `/cnt_pkg/go` |
| Rust versions from rustup | `/cnt_pkg/rustup` |

Keep to these places, and do not replace files that come from another overlay. After a freeze, the old files can come back.
