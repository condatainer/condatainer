# LSF for testing

IBM Spectrum LSF Community Edition in a container, on one machine or two. The Community Edition is free, but IBM does not allow passing it on. **Never push the image.**

## Get the archive

1. Open the [LSF product page](https://www.ibm.com/products/spectrum-lsf). It leads to the [Community Edition download page](https://early-access.ibm.com/software/support/trial/cst/programwebsite.wss?siteId=680).
2. Download `lsfsce<version>-x86_64.tar.Z`.
3. Put it in `~/lsf`. For another folder, set `LSF_DIR` to its full path.
   Docker copies the whole folder, so keep only the archive in it.

## Settings

| Variable | Default | Meaning |
|---|---|---|
| `LSF_VERSION` | `10.2.0.15` | The version in the archive's name. It is also the image tag. |
| `LSF_DIR` | `~/lsf` | The folder with the archive. |
| `ACCEPT_LICENSE` | `N` | `Y` accepts IBM's license. The build stops without it. |

- The download page has only the latest version. If yours is newer, set `LSF_VERSION` to it.
- Only 10.2.0.15 is tested.
- To keep the settings, put them in a file named `.env` in this folder. Compose reads it:

  ```bash
  LSF_VERSION=10.2.0.15
  ACCEPT_LICENSE=Y
  ```

## Two machines

```bash
ACCEPT_LICENSE=Y docker compose up -d --build
docker compose exec head su - lsfuser
docker compose down -v
```

- `head` is the management host and a node. `node2` is only a node. Both share `/home`.
- `head` is `ok` in `bhosts` after about 10 seconds. `node2` stays `closed` for up to a minute.
- LSF may put every slot on one machine. To use both: `#BSUB -R "span[ptile=1]"`.
- `down -v` deletes the shared `/home` too.

## One machine

```bash
docker build -t lsf:10.2.0.15 --build-context lsf=$HOME/lsf --build-arg ACCEPT_LICENSE=Y .
docker run -dit --privileged --name lsf -h head lsf:10.2.0.15
docker exec -it lsf su - lsfuser
```

For another version, add `--build-arg LSF_VERSION=<version>`.

## Restarting

LSF may not come back after `docker restart`: every command says `LSF is down`. Make new containers instead. This forgets the jobs and keeps the shared `/home`:

```bash
docker compose up -d --force-recreate
```

## In the container

- `lsfuser` submits jobs, and `lsfadmin` manages LSF.
- `--privileged` lets Apptainer run inside.
- MPICH is in `/usr/lib64/mpich/bin`. Put it on `PATH` before submitting an MPI job.
- Memory limits are enforced with cgroups. A job over its `-M` is killed at once, with `TERM_MEMLIMIT`.
- About 1 job in 300 exits with code 255 before it starts, seen only while other jobs were killed over memory. Submit it again.
