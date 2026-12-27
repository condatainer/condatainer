# OpenPBS for testing

OpenPBS in a container, on one machine or two. It is built from the source on [GitHub](https://github.com/openpbs/openpbs).

## Version

`OPENPBS_VERSION` is the version to build, `23.06.06` by default. It is also the image tag.

- Take one from the [list of releases](https://github.com/openpbs/openpbs/releases), without the `v`.
- 23.06.06 and 22.05.11 are tested. 22.05.11 calls itself `20.0.0` in `qsub --version`.
- For two machines, set it on the command line, or in a file named `.env` in this folder:

  ```bash
  OPENPBS_VERSION=23.06.06
  ```

## Two machines

```bash
docker compose up -d --build
docker compose exec head su - pbsuser
docker compose down -v
```

- `head` has the server and is a node. `node2` is only a node. Both share `/home`.
- Both are `free` in `pbsnodes -a` about 20 seconds after they start. Until then PBS says `Connection refused`.
- PBS may put several chunks on one machine. To use both: `#PBS -l place=scatter`.
- `down -v` deletes the shared `/home` too.

## One machine

```bash
docker build -t openpbs:23.06.06 .
docker run -dit --privileged --name openpbs -h pbs openpbs:23.06.06
docker exec -it openpbs su - pbsuser
```

For another version, add `--build-arg OPENPBS_VERSION=<version>` and change the tag.

## In the container

- `pbsuser` submits jobs, and root manages PBS.
- `--privileged` lets Apptainer run inside.
- MPICH is in `/usr/lib64/mpich/bin`. Put it on `PATH` before submitting an MPI job.
- Job history is off, the PBS default. As root, to turn it on:

  ```bash
  qmgr -c "set server job_history_enable=True"
  ```
