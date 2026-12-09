# Memo: pflag 1.1.0 adds `[=true|false]` to bool flags in help

CondaTainer stays on `github.com/spf13/pflag` v1.0.10. This memo holds what v1.1.0 changes here.

## Symptom

- A bool flag prints as `--debug[=true|false]`, and so does `-h, --help`.
- A switch from `settings.AddSwitch`, such as `--no-submit`, gets the suffix too.
- A bool flag from `settings.AddFlag` does not, so help is inconsistent.
- The longer names push the whole description column to the right.
- The generated CLI reference loses its flag tables. Table rows that start with a flag drop from 245 to 8.

## Cause

- pflag adds the suffix to every flag whose value has `IsBoolFlag` and the type `bool`.
- No setting turns it off. [spf13/pflag#454](https://github.com/spf13/pflag/issues/454) asks for one.
- `cliFlagLine` in `cmd/gen_internal_reference.go` does not match a flag name followed by the suffix.

## Other changes in v1.1.0

- A bad value reads better: `must be true or false` instead of `strconv.ParseBool: parsing "x": invalid syntax`.
- `FParseErrWhitelist.UnknownFlags` still passes unknown flags through.

## Dependabot

- `.github/dependabot.yml` ignores pflag 1.1.0 only.
- A later release is proposed. A test fails on its pull request if the suffix is still there.
