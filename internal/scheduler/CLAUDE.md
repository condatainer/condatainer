# internal/scheduler

Every scheduler behaves differently. A claim about one is true only after it ran on that scheduler.

## Rules

- Never infer a scheduler's behavior from another one, or from the existing code or its comments.
  - Exit codes, output text, state names and what a command does for a missing, finished or unreachable job all differ.
- A fact about a command needs a run on the real scheduler.
  - SLURM runs on the site cluster, through `condatainer host-run`.
  - PBS, LSF and HTCondor need their own system. Without one, the behavior stays unverified.
- Do not stand in a mock scheduler or a guess for a run. A job submission needs the user's approval first.
- A change for one scheduler leaves the others as they are. Do not copy a fix across because the code looks alike.
- Code written without a run on the scheduler is listed in that scheduler's README.md under "To verify". Add to the list when writing such code.
- A fact that was measured goes in the README.md of that scheduler's package, with the version it was measured on. Take it off "To verify".

## Testing

- An unreachable controller can be tested without touching the real one.
  - SLURM: copy `slurm.conf`, set `SlurmctldHost=localhost` and `SlurmctldPort=1`, and run the tools with `SLURM_CONF` set to the copy.
- Test with IDs that never existed and with a job that has finished, since a scheduler may treat them differently.
- Run the tool for its exit code and its output text, since a scheduler may use either to tell the cases apart.
