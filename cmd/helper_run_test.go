package cmd

import "testing"

func TestParsePostScriptHelperFlags(t *testing.T) {
	flags, rest, err := parsePostScriptHelperFlags([]string{
		"-m", "16g",
		"--cpu=6",
		"-t12h",
		"--gpu", "a100:1",
		"-eenv.img",
		"-o", "one.sqfs",
		"--overlay=two.sqfs",
		"-w", "work/dir",
		"--new",
	})
	if err != nil {
		t.Fatalf("parsePostScriptHelperFlags returned error: %v", err)
	}
	if !flags.memSet || flags.mem != "16g" {
		t.Fatalf("mem flag = (%v, %q), want (true, 16g)", flags.memSet, flags.mem)
	}
	if !flags.cpusSet || flags.cpus != 6 {
		t.Fatalf("cpus flag = (%v, %d), want (true, 6)", flags.cpusSet, flags.cpus)
	}
	if !flags.timeSet || flags.time != "12h" {
		t.Fatalf("time flag = (%v, %q), want (true, 12h)", flags.timeSet, flags.time)
	}
	if !flags.gpuSet || flags.gpu != "a100:1" {
		t.Fatalf("gpu flag = (%v, %q), want (true, a100:1)", flags.gpuSet, flags.gpu)
	}
	if !flags.envSet || flags.env != "env.img" {
		t.Fatalf("env flag = (%v, %q), want (true, env.img)", flags.envSet, flags.env)
	}
	if !flags.cwdSet || flags.cwd != "work/dir" {
		t.Fatalf("cwd flag = (%v, %q), want (true, work/dir)", flags.cwdSet, flags.cwd)
	}
	if !flags.newSet {
		t.Fatalf("new flag = %v, want true", flags.newSet)
	}
	if len(flags.overlays) != 2 || flags.overlays[0] != "one.sqfs" || flags.overlays[1] != "two.sqfs" {
		t.Fatalf("overlays = %#v, want [one.sqfs two.sqfs]", flags.overlays)
	}
	if len(rest) != 0 {
		t.Fatalf("rest = %#v, want none", rest)
	}
}

func TestParsePostScriptHelperFlagsAccountAndPartition(t *testing.T) {
	flags, rest, err := parsePostScriptHelperFlags([]string{
		"-Amyproj",
		"--partition", "gpu",
	})
	if err != nil {
		t.Fatalf("parsePostScriptHelperFlags returned error: %v", err)
	}
	if !flags.accountSet || flags.account != "myproj" {
		t.Fatalf("account flag = (%v, %q), want (true, myproj)", flags.accountSet, flags.account)
	}
	if !flags.partitionSet || flags.partition != "gpu" {
		t.Fatalf("partition flag = (%v, %q), want (true, gpu)", flags.partitionSet, flags.partition)
	}
	if len(rest) != 0 {
		t.Fatalf("rest = %#v, want none", rest)
	}

	flags, rest, err = parsePostScriptHelperFlags([]string{"-p", "gpu"})
	if err != nil {
		t.Fatalf("parsePostScriptHelperFlags returned error: %v", err)
	}
	if !flags.partitionSet || flags.partition != "gpu" {
		t.Fatalf("-p partition flag = (%v, %q), want (true, gpu)", flags.partitionSet, flags.partition)
	}
	if len(rest) != 0 {
		t.Fatalf("rest = %#v, want none", rest)
	}
}

func TestParsePostScriptHelperFlagsPassesThroughAfterDoubleDash(t *testing.T) {
	_, rest, err := parsePostScriptHelperFlags([]string{"-m", "16g", "--", "--mem", "helper-value"})
	if err != nil {
		t.Fatalf("parsePostScriptHelperFlags returned error: %v", err)
	}
	if len(rest) != 3 || rest[0] != "--" || rest[1] != "--mem" || rest[2] != "helper-value" {
		t.Fatalf("rest = %#v, want [-- --mem helper-value]", rest)
	}
}

func TestParsePostScriptHelperFlagsRequiresValues(t *testing.T) {
	if _, _, err := parsePostScriptHelperFlags([]string{"-m"}); err == nil {
		t.Fatal("expected missing -m value to return an error")
	}
	if _, _, err := parsePostScriptHelperFlags([]string{"--cpu=0"}); err == nil {
		t.Fatal("expected invalid --cpu value to return an error")
	}
}

func TestParsePostScriptHelperFlagsWait(t *testing.T) {
	flags, rest, err := parsePostScriptHelperFlags([]string{"--wait", "--mem", "8g"})
	if err != nil || !flags.waitSet || len(rest) != 0 {
		t.Fatalf("--wait: flags.waitSet=%v rest=%#v err=%v", flags.waitSet, rest, err)
	}
	if _, _, err := parsePostScriptHelperFlags([]string{"--wait=1"}); err == nil {
		t.Fatal("--wait=1 should be rejected: the flag takes no value")
	}
}

func TestParsePostScriptHelperFlagsExcludeNodes(t *testing.T) {
	flags, _, err := parsePostScriptHelperFlags([]string{"--exclude-nodes", "a, b.example"})
	if err != nil {
		t.Fatal(err)
	}
	if !flags.excludeSet || len(flags.exclude) != 2 || flags.exclude[0] != "a" || flags.exclude[1] != "b.example" {
		t.Fatalf("exclude flag = (%v, %#v), want (true, [a b.example])", flags.excludeSet, flags.exclude)
	}
	flags, _, err = parsePostScriptHelperFlags([]string{"--exclude-nodes="})
	if err != nil {
		t.Fatal(err)
	}
	if !flags.excludeSet || flags.exclude == nil || len(flags.exclude) != 0 {
		t.Fatalf("empty exclude flag = (%v, %#v), want (true, empty non-nil)", flags.excludeSet, flags.exclude)
	}
	if _, _, err := parsePostScriptHelperFlags([]string{"--exclude-nodes", "a;b"}); err == nil {
		t.Fatal("a name with shell syntax should be refused")
	}
}

func TestParsePostScriptHelperFlagsEnvOverlay(t *testing.T) {
	flags, rest, err := parsePostScriptHelperFlags([]string{"--env-overlay", "env.img", "--env=x.img"})
	if err != nil {
		t.Fatal(err)
	}
	if !flags.envSet || flags.env != "env.img" {
		t.Errorf("--env-overlay = (%v, %q), want (true, env.img)", flags.envSet, flags.env)
	}
	if len(rest) != 1 || rest[0] != "--env=x.img" {
		t.Errorf("--env is not a helper flag and stays with the script: %#v", rest)
	}
}
