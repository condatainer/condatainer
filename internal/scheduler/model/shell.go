package model

// ShellSettings are the job settings that a submit command reads from the variables of the shell. They win over a script and lose to a flag.
//   - An empty field is not set.
//   - Resources is laid over a script's. NoTimeLimit and WholeNodeMem say that the shell asks for all of it, which no figure holds.
type ShellSettings struct {
	Resources    ResourceSpec
	NoTimeLimit  bool
	WholeNodeMem bool

	Partition, Account      string
	JobName, Stdout, Stderr string
}

// ApplyResources lays the resources over rs. A limit that the shell lifts becomes 0, so the job script has none of its own.
func (s ShellSettings) ApplyResources(rs *ResourceSpec) {
	rs.Override(&s.Resources)
	if s.NoTimeLimit {
		rs.Time = 0
	}
	if s.WholeNodeMem {
		rs.MemPerRankMB, rs.MemPerCpuMB, rs.MemPerNodeMB = 0, 0, 0
	}
}

// ApplyTarget lays the partition and the account over rc.
func (s ShellSettings) ApplyTarget(rc *RuntimeConfig) {
	setText(&rc.Partition, s.Partition)
	setText(&rc.Account, s.Account)
}

// ApplyNameAndLog lays the name and the log paths over rc. A job whose log CondaTainer reads keeps its own.
func (s ShellSettings) ApplyNameAndLog(rc *RuntimeConfig) {
	setText(&rc.JobName, s.JobName)
	setText(&rc.Stdout, s.Stdout)
	setText(&rc.Stderr, s.Stderr)
}

func setText(field *string, value string) {
	if value != "" {
		*field = value
	}
}
