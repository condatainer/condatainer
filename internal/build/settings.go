package build

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/condatainer/condatainer/internal/artifact"
	"github.com/condatainer/condatainer/internal/config"
	"github.com/condatainer/condatainer/internal/scheduler"
	"github.com/condatainer/condatainer/internal/scheduler/jobscript"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/settings"
)

const (
	// Data is large and read sequentially, so it takes the bigger block; an app
	// is many small files where a big block wastes read bandwidth.
	defaultBlockSize     = "128k"
	defaultDataBlockSize = "512k"
)

var (
	keyLogsDir = settings.Path("build.logs_dir",
		settings.DefaultFunc(func() any { return DefaultLogsDir() }),
		settings.Order(2),
		settings.Help("Where build and restore job logs go. $SCRATCH/logs when SCRATCH is set, else $HOME/logs."))

	keyAlwaysSubmit = settings.List("build.always_submit",
		settings.Order(3), settings.MergeLists(),
		settings.Validate(validateSubmitKind),
		settings.Accepts("a list of data, app, os or all"),
		settings.Suggest(submitAll, string(artifact.TypeData), string(artifact.TypeApp), string(artifact.TypeOS)),
		settings.Help("Kinds of build always submitted as scheduler jobs, even when the recipe has no scheduler directives: data, app, os or all. A build a job cannot reproduce stays in the foreground."))

	keyNcpu = settings.Int("build.ncpu",
		settings.Default(config.DefaultNcpu), settings.Min(1), settings.Order(4),
		settings.Help("CPUs for a build job."),
		settings.Suggest("4", "8", "16", "32"))

	keyMem = settings.MemoryMB("build.mem",
		settings.Default("8G"), settings.Order(5),
		settings.Help("Memory for a build job."),
		settings.Suggest("4g", "8g", "16g", "32g"))

	keyTime = settings.Walltime("build.time",
		settings.Default("2h"), settings.Order(6),
		settings.Help("Time limit for a build job."),
		settings.Suggest("1h", "2h", "4h", "8h"))

	keyCompressArgs = settings.String("build.compress_args",
		settings.Default("zstd"), settings.Order(7),
		settings.Normalize(ArgsForCompress),
		settings.Accepts("a preset ("+strings.Join(CompressNames(), ", ")+") or mksquashfs arguments"),
		settings.Help("mksquashfs compression arguments, or a preset name such as zstd-high."),
		settings.Suggest(CompressNames()...))

	keyBlockSize = settings.String("build.block_size",
		settings.Default(defaultBlockSize), settings.Order(8),
		settings.Validate(validateBlockSize), settings.Accepts(blockSizeAccepts),
		settings.Help("SquashFS block size of every overlay except data."),
		settings.Suggest(BlockSizeCompletions...))

	keyDataBlockSize = settings.String("build.data_block_size",
		settings.Default(defaultDataBlockSize), settings.Order(9),
		settings.Validate(validateBlockSize), settings.Accepts(blockSizeAccepts),
		settings.Help("SquashFS block size of data overlays."),
		settings.Suggest(BlockSizeCompletions...))

	keyPartition = settings.String("build.partition",
		settings.Order(10),
		settings.AllowEmpty(),
		settings.Help("Partition or queue for build jobs. Empty uses scheduler.partition."),
		settings.Show(inheritsScheduler("scheduler.partition")))

	keyAccount = settings.String("build.account",
		settings.Order(11),
		settings.AllowEmpty(),
		settings.Help("Account build jobs are submitted under. Empty uses scheduler.account."),
		settings.Show(inheritsScheduler("scheduler.account")))
)

func inheritsScheduler(key string) func(string) string {
	return func(stored string) string {
		if stored == "" {
			return "(" + key + ")"
		}
		return stored
	}
}

// CompressArgs is the mksquashfs compression argument string.
func CompressArgs() string { return keyCompressArgs.Get() }

// BlockSize is the SquashFS block size of every overlay except data.
func BlockSize() string { return keyBlockSize.Get() }

// DataBlockSize is the SquashFS block size of data overlays.
func DataBlockSize() string { return keyDataBlockSize.Get() }

// JobPartition is the partition build jobs are submitted to: build.partition, else scheduler.partition, else "" for the scheduler's own default.
func JobPartition() string {
	if p := keyPartition.Get(); p != "" {
		return p
	}
	return scheduler.Partition()
}

// JobAccount is the account build jobs are submitted under: build.account, else scheduler.account, else "" for the scheduler's own default.
func JobAccount() string {
	if a := keyAccount.Get(); a != "" {
		return a
	}
	return scheduler.Account()
}

// SetJobTarget points a build job at the configured partition and account.
// A recipe never names either: it moves between clusters, and the names belong to one.
func SetJobTarget(specs *model.ScriptSpecs) {
	specs.Control.Partition = JobPartition()
	specs.Control.Account = JobAccount()
}

// ApplyShellSettings lays what the submit command reads from the shell over a build job, but its name and log, which are the build's own.
func ApplyShellSettings(k *model.Kind, specs *model.ScriptSpecs) error {
	shell, err := scheduler.ShellSettings(k, specs)
	if err != nil {
		return err
	}
	shell.ApplyTarget(&specs.Control)
	if specs.Spec != nil {
		shell.ApplyResources(specs.Spec)
	}
	return nil
}

// jobNamePrefix starts every build job's name, apart from a helper's "cnt-h-".
const jobNamePrefix = "cnt-b-"

// SetJobName gives a build job the name "cnt-b-" plus the recipe's own #NAME:, or plus the name/version, made valid, when it sets none.
func SetJobName(specs *model.ScriptSpecs, nameVersion string) {
	name := specs.Control.JobName
	if name == "" {
		name = jobscript.SanitizeJobName(nameVersion)
	}
	if !strings.HasPrefix(name, jobNamePrefix) {
		name = jobNamePrefix + name
	}
	specs.Control.JobName = name
}

// submitAll stands for every kind of build in build.always_submit.
const submitAll = "all"

func validateSubmitKind(kind string) error {
	switch kind {
	case submitAll, string(artifact.TypeData), string(artifact.TypeApp), string(artifact.TypeOS):
		return nil
	}
	return fmt.Errorf("%q is not a build kind: use data, app, os or all", kind)
}

// AlwaysSubmit reports whether a build of this kind is submitted even without scheduler directives.
func AlwaysSubmit(kind artifact.Type) bool {
	return slices.ContainsFunc(keyAlwaysSubmit.Get(), func(k string) bool { return k == submitAll || k == string(kind) })
}

// LogsDir is where build and restore job logs go.
func LogsDir() string { return keyLogsDir.Get() }

// DefaultSpec is the resource request of a build job.
func DefaultSpec() model.ResourceSpec {
	return model.ResourceSpec{CpusPerRank: keyNcpu.Get(), MemPerNodeMB: keyMem.Get(), Time: keyTime.Get()}
}

// DefaultLogsDir is where build and restore job logs land when build.logs_dir is not set: $SCRATCH/logs when SCRATCH is set, else $HOME/logs.
func DefaultLogsDir() string {
	if scratch := os.Getenv("SCRATCH"); scratch != "" {
		return filepath.Join(scratch, "logs")
	}
	return filepath.Join(os.Getenv("HOME"), "logs")
}

// BlockSizeCompletions lists common mksquashfs block sizes for shell completion
var BlockSizeCompletions = []string{"64k", "128k", "256k", "512k", "1m"}

// IsValidBlockSize validates a mksquashfs -b value.
// Must be a power of two between 4096 and 1048576 (1M), with optional k/K or m/M suffix.
func IsValidBlockSize(size string) bool {
	if size == "" {
		return false
	}
	s := strings.ToLower(size)
	var multiplier int64 = 1
	if strings.HasSuffix(s, "k") {
		multiplier = 1024
		s = s[:len(s)-1]
	} else if strings.HasSuffix(s, "m") {
		multiplier = 1024 * 1024
		s = s[:len(s)-1]
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return false
	}
	bytes := n * multiplier
	// mksquashfs requires power of two, between 4096 and 1048576 (1M)
	return bytes >= 4096 && bytes <= 1048576 && (bytes&(bytes-1)) == 0
}

func validateBlockSize(size string) error {
	if !IsValidBlockSize(size) {
		return errBlockSize
	}
	return nil
}

const blockSizeAccepts = "a power of two from 4k to 1m, such as 128k or 1m"

var errBlockSize = errors.New("must be a power of two between 4096 and 1M, such as 64k, 128k, 512k or 1m")
