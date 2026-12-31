# internal/scheduler/pbs

- PBS means PBS Pro or OpenPBS. Torque is not supported.

## Job variables

- PBS has no per-rank variable. `NCPUS` and `OMP_NUM_THREADS` are both the first chunk's `ompthreads`, else its `ncpus`, which counts every rank on the node.
  - `NCPUS` is not the exported name, since one name would mean two things.
  - The reader takes `NCPUS`. It is right for one rank per chunk, such as an interactive allocation, and for a chunk that sets `ompthreads`.
  - A run finds `OMP_NUM_THREADS` already set, so it adds nothing.
- PBS Pro sets `PBS_TASKNUM=1` in every job, so it is not read.
- A shell opened with `ssh` on a node of an MPI job is not supported.
- PBS documents no variable with a running job's memory, so a job gives none.

## Select, time and log

- Ranks with no node count are one chunk per rank, with no `place`, so the site's default decides. PBS Pro's own default is `free`. The memory of each chunk is the memory of one rank.
- Ranks that do not divide over the nodes are two chunks. GPUs for each rank are counted for each chunk.
  - Full nodes take the rounded-up count and one node takes the rest, when that fills the nodes exactly.
  - Otherwise the remainder nodes take one rank more than the others, as SLURM's block layout does.
  - A node left with no rank is dropped.
- A select count is chunks, and a chunk is taken from one vnode. The writer sets no `place=scatter`, so the node count is the chunk count, which a host shared by two chunks makes too high.
- One log for both streams is `-o` with `-j oe`, never `-o` and `-e` on one path, since PBS copies one stream over the other.
- PBS Pro has no working directory directive, so the job script changes into it. `#PBS -d` is TORQUE's, and `qsub` rejects it.
- A select with several `+` chunks is accepted only when it is consistent. Otherwise it is rejected: no spec is built, and `run` refuses to submit the script.
  - CPUs per rank are the same in every chunk, and `ncpus` divides by `mpiprocs`.
  - Every chunk has the same ranks, and a single last one may have fewer. The spec holds one number of ranks per node, so any other layout would be written back as a different one.
  - Memory is the same per CPU in every chunk, or the same per node in every chunk, or absent from all of them. Memory in some chunks only is rejected.
- A select resource outside `ncpus`, `mpiprocs`, `ompthreads`, `mem` and `ngpus` is kept as written, in the same order, and written into every chunk.
  - Site resources such as `gpu_id` or a GPU model mean nothing to another scheduler, so only PBS writes them.
  - Chunks that differ in them, or a part that is not `key=value`, leave the script unparsed.
- A size without a unit is bytes, and `30mw` is 30 megawords of 8 bytes, 240 MB. Measured on 23.06.06.
  - PBS takes `300m` for `300mb`, and refuses a fraction.
- `ompthreads` is the CPUs per rank, written in every chunk with more than one rank.
  - A read value that differs has no field in the spec, so the script is unparsed.
  - A script that wants other thread counts sets `OMP_NUM_THREADS` in its body.
- A PBS time is `[[HH:]MM:]SS`, so a bare number is seconds and `1:30` is a minute and a half.

## MPI

- PBS ships its own `mpiexec` and adds its directory to every `PATH`. It only starts another `mpiexec`, and a job without one fails.
  - So it is not taken as the host's MPI, and the real one is called directly.

## Submit

- `qsub -z` prints no ID, so a script's `-z` is not written. Measured on 18.1.4 and 23.06.06.
- A site can set it in `default_qsub_arguments`, and no option of `qsub` turns it off.
  - The job is then found by `Submit_arguments`, which ends with the path of the script. Every job script has a name of its own.
  - A match by job name or by time could be another job. So could one of several, and the ID is then unknown.
  - `qstat -f` is asked without `-x`, which fails on 23.06.06 with no job history. A job that has ended by then is not found.
- A job with an unknown ID keeps its files, since it may run.

## Arrays

- PBS Pro 19.0.0 refuses a limit, `-J 1-5%2`, and OpenPBS 23.06.06 takes and obeys it. The first version with it is not known.
  - The version is not checked. `qsub` refuses with `illegal -J value`, and the error names the limit.
  - `qsub` says the same for a wrong range, so the limit is named only when the range is right without it. Any other refusal is shown in PBS's words.
  - The limit is never dropped, since the user set it to protect something.
- Both refuse a range of one task, `-J 1-1`. An `--array` file of one line is submitted as a plain job.
- `PBS_JOBID` is the ID of the task, `7[2].server`. `PBS_ARRAY_ID` is the array's, `7[].server`, the ID `qsub` printed.

## Dependencies

- `qsub` exits 0 for a job that waits for an ended one, so its answer says nothing.
  - With no job history, both versions drop the new job without a message.
  - With history, PBS Pro 19.0.0 holds it for ever, even when the first job succeeded. OpenPBS 23.06.06 runs it.
- So the state of each job is read before `qsub`. A dependency that is already met is not written, and one that can never be met is refused.
- An ID with no record is refused, `afterany` included. The job may have ended, or the ID may be wrong.
- A job that ends between the check and `qsub` is still lost with no history. Nothing in PBS closes that gap.

## Jobs and cancel

- Jobs are read as JSON, one call for every ID. Measured on PBS Pro 19.0.0, OpenPBS 22.05.11 and 23.06.06:
  - `qstat -x` answers for jobs that wait, run and ended. With no job history on the server it exits 0 and prints no job, not even a running one.
    So an empty answer is followed by a call without `-x`.
  - The jobs that exist are on stdout, and each ID with no record has its line on stderr, `Unknown Job Id`. The exit status is then 153.
    That line can be printed in the middle of the document, so the two streams are read apart.
  - Without `-x` an ended job is `Job has finished`, exit 35.
  - It exits 255 with `cannot connect to server` when the server is stopped.
- An error line that is about no ID makes the whole answer an error, since the document then says nothing of the jobs it lacks.
- `qstat -f` shows every user's jobs where the server has `query_other_jobs`, so the owner is checked.
- `qdel` takes every ID in one call. It deletes what it can and has a line for each other.
  - PBS Pro 19.0.0 prints `Job has finished` without the ID. With several IDs that job counts as cancelled, since nothing tells which one it is.
  - A stopped server is exit 111 or 162, by version.
- States, measured on OpenPBS 23.06.06 and 22.05.11:
  - `H` is a held job with `substate` 20, and a job that waits for another with 22. A job that is both has 22, and reads as pending.
  - A task of a held array is `Q`. Its `substate` is 20 on 18.1.4, 19.0.0 and 20.0.1, and 10 on 22.05.11 and 23.06.06.
  - So a task takes the `substate` of its array, which is 20 on each. The ID of one task alone has no row for the array, and reads as pending.
  - `S` is a suspended job. Only an admin can suspend one.
  - An array that runs already has an `Exit_status`, which is not read. A task that ended in it is `X`.
- `substate` 91 is a deleted job. Its `Exit_status` is 271, which PBS Pro 19.0.0 also gives a job over its time or memory.
  - So such a job is failed with no reason on 19.0.0. OpenPBS says -29 for the time and -27 for the memory.
- A job that never ran has no `Exit_status`. One dropped since its dependency failed has `substate` 92, the same as a success.
- PBS does not say which parent keeps a job waiting. A parent is shown as the failed one only when it is the only one.
- A held job has no `comment`, so its reason is the kind of hold.
- The nodes of a job that waits are shown only for one chunk, since chunks can share a host.
- `resources_used` of a running job is updated now and then, so its elapsed time is counted from its start by the server's clock.
- `obittime` is the end of a job. PBS Pro 19.0.0 has only `mtime`.

## Queues

- Nodes are read with `pbsnodes -av`. With `-a`, the vnodes of a host are one record that has `<various>` where they differ.
- The vnodes of a host add up, since one chunk of a job can span them.
- The queues, the nodes and the server are read as JSON, one call each, at the same time. `qstat` of OpenPBS 23.06.06 takes 0.2 seconds whatever it reads.
- A queue's own `resources_max` replaces the server's, even when it is the larger one.
- `resources_max.ncpus` and `.mem` are for one job, so they are not read as the size of a node.
- A site ties a queue to nodes by `queue` on the node, or by a resource of its own in the queue's `default_chunk`.
- A queue that only some users, groups or hosts may use is shown as any other. Whether this user is one of them is the server's to say.
- A node with no `queue` serves every queue that has no node of its own, and one that names a queue serves only that queue. Jobs were run in both cases.
- A queue that is not enabled refuses jobs, and one that is not started takes them and runs none. Both are down for `partitions`.

## Excluded nodes

- PBS has no directive for it, so a PBS submit with any list set is refused.

## Whose `qsub` it is

- PBS, LSF, Torque and Grid Engine each have a `qsub`. Only PBS Pro's and OpenPBS's reads `#PBS` directives as they are written here.
- `pbs_rstat` beside `qsub` says PBS. Every open PBS release from 14.1.0 to 23.06.06 has it, also in its client package.
- `qconf` beside it says Grid Engine. `SGE_ROOT` does not, since Debian's package does not set it.
- Any other `qsub` is run with `--version`, and only `pbs_version` in the answer is PBS. The exit code says nothing, since Torque exits 0.
- Nothing is saved between commands. The files are found faster than a cache is read, and a cache goes wrong when a site changes its scheduler.

| `qsub --version` of | prints | exit |
|---|---|---|
| OpenPBS 23.06.06, PBS Pro 19.0.0 | `pbs_version = 23.06.06` | 0 |
| Torque 4.2.10 | `Version: 4.2.10` and a commit | 0 |
| LSF 10.1.0.15 | `No command is specified.` | 255 |
| Grid Engine, Debian 12 | `invalid option argument "--version"` | 2 |

## To verify

What the code assumes and no run has shown. Check each on the real scheduler, then move the result to its section.

- Where `qsub` prints a site's note for a job it accepts. A `queuejob` hook that prints makes `qsub` fail on 18.1.4 and 23.06.06, so it needs a site with a wrapper or a `qsub` plugin.
- The first PBS version that takes `-J 1-5%2`.
- `Hold_Types` `o` and `s` read as an operator and a system hold.
- `Resource_List.ngpus` is shown as the GPUs of a job. No job with real GPUs was run.
- A job that was moved to another server, `M`, reads as unknown.
