# internal/scheduler/jobenv

The names of a job's environment: what each scheduler sets, and the resource variables a CondaTainer job script exports.

## Decisions

- One owner for every list of these names. The scheduler's exports and job checks, `config`'s tmp directory, `testenv` and the helper's `#PARAM:` check walk the same lists.
  - A name read in one place stays a literal there.
- It imports no other condatainer package. `testenv` clears these names, and scheduler's own tests import `testenv`, so only a leaf can serve both.
- Each scheduler is one row: its prefixes, the variable set in every job, the job ID variable and the tmp variable. Every walk over the schedulers takes the rows in one order.
- Only names a job holds belong here. `CNT_` is CondaTainer's whole namespace, and `PATH`, `HOME` and `TMPDIR` are the system's, so none is held here.
  - A package that writes a `CNT_` name keeps its own unexported constant.
- A prefix stands for a scheduler's names. Each scheduler sets dozens and adds more, so they are never listed.
  - The names a scheduler sets outside its prefixes, such as `NCPUS`, `OMP_NUM_THREADS` or `CUDA_VISIBLE_DEVICES`, are as endless, so none is held here.
- `SBATCH_`, `SALLOC_` and `SRUN_` are SLURM's too. They are read at submission, and a job inherits them.
- Apptainer's prefixes belong to `runtime/apptainer`.
