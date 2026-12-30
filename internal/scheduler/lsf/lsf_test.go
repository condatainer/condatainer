package lsf

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/directive"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/scheduler/schedulertest"
	"github.com/condatainer/condatainer/internal/testenv"
)

// LSF copies the environment unless a script says otherwise, so only a limiting
// -env is rewritten.
func TestLsfFullEnv(t *testing.T) {
	tests := []struct {
		name     string
		flags    []string
		want     []string
		wantNote bool
	}{
		{"no directive", []string{"-q long"}, []string{"-q long"}, false},
		{"limited", []string{"-q long", `-env "none, FOO=bar"`}, []string{"-q long", `-env "all, FOO=bar"`}, true},
		{"already everything", []string{`-env "all, FOO=bar"`}, []string{`-env "all, FOO=bar"`}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			notes := schedulertest.CaptureEnvNotes(t)
			if got := lsfFullEnv(tt.flags); !slices.Equal(got, tt.want) {
				t.Errorf("flags = %q, want %q", got, tt.want)
			}
			if got := len(*notes) > 0; got != tt.wantNote {
				t.Errorf("notes = %v, want one: %v", *notes, tt.wantNote)
			}
		})
	}
}

// newTestLsfClient creates an LSF scheduler instance for testing
// without requiring bsub to be installed
func newTestLsfClient() *lsfClient {
	return &lsfClient{
		bsubBin:    "/usr/bin/bsub",
		bjobsBin:   "/usr/bin/bjobs",
		lshostsBin: "/usr/bin/lshosts",
		jobIDRe:    regexp.MustCompile(`Job <(\d+)> is submitted`),
	}
}

// lsfSite makes this machine an LSF host whose bparams says what a plain rusage[mem=X] is for: each task, or each host.
func lsfSite(t *testing.T, perTask bool) {
	t.Helper()
	answer := "N"
	if perTask {
		answer = "Y"
	}
	dir := t.TempDir()
	for name, body := range map[string]string{"bsub": ":", "bparams": "echo '    RESOURCE_RESERVE_PER_TASK = " + answer + "'"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/bash\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
}

// Test that scheduler uses outputDir for log files
func TestLsfCreateScriptUsesOutputDir(t *testing.T) {
	tmpOutputDir := t.TempDir()

	jobSpec := &model.JobSpec{
		Name:    "lsftest/job",
		Command: "echo 'hello'",
		Specs: &model.ScriptSpecs{
			RemainingFlags: []string{},
			Spec:           &model.ResourceSpec{CpusPerRank: 1, Nodes: 1},
		},
	}

	scriptPath, err := writeScript(jobSpec, tmpOutputDir)
	if err != nil {
		t.Fatalf("writeScript failed: %v", err)
	}

	// Ensure the generated script uses outputDir for logs
	logPath := filepath.Join(tmpOutputDir, "lsftest--job.log")
	content, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatalf("Failed to read generated script: %v", err)
	}
	if !strings.Contains(string(content), fmt.Sprintf("-o %s", logPath)) {
		t.Errorf("Generated script does not contain expected output path %s\nScript:\n%s", logPath, string(content))
	}
	// Verify single-node enforcement via span
	if !strings.Contains(string(content), `span[hosts=1]`) {
		t.Errorf("Generated script does not contain span[hosts=1]\nScript:\n%s", string(content))
	}
}

func TestLsfArrayLimitFollowsTheIndexList(t *testing.T) {
	for limit, want := range map[int]string{0: `-J "a[1-5]"`, 2: `-J "a[1-5]%2"`} {
		got, err := lsfDirectives(&model.JobSpec{
			Specs: &model.ScriptSpecs{Control: model.RuntimeConfig{JobName: "a"}},
			Array: &model.ArraySpec{Count: 5, Limit: limit},
		}, model.Host{})
		if err != nil || !slices.Contains(got, want) {
			t.Errorf("limit %d: %q, %v, want %s", limit, got, err, want)
		}
	}
}

func TestLsfEmailParsing(t *testing.T) {
	tests := []struct {
		name         string
		scriptLines  []string
		wantBegin    bool
		wantEnd      bool
		wantFail     bool
		wantMailUser string
	}{
		{
			name: "begin and end notifications",
			scriptLines: []string{
				"#!/bin/bash",
				"#BSUB -B",
				"#BSUB -N",
				"#BSUB -u test@example.com",
			},
			wantBegin:    true,
			wantEnd:      true,
			wantFail:     false,
			wantMailUser: "test@example.com",
		},
		{
			name: "begin only",
			scriptLines: []string{
				"#!/bin/bash",
				"#BSUB -B",
			},
			wantBegin: true,
			wantEnd:   false,
			wantFail:  false,
		},
		{
			name: "end only",
			scriptLines: []string{
				"#!/bin/bash",
				"#BSUB -N",
			},
			wantBegin: false,
			wantEnd:   true,
			wantFail:  false,
		},
		{
			name: "mail user without notifications",
			scriptLines: []string{
				"#!/bin/bash",
				"#BSUB -u admin@company.com",
			},
			wantBegin:    false,
			wantEnd:      false,
			wantFail:     false,
			wantMailUser: "admin@company.com",
		},
		{
			name: "no email directives",
			scriptLines: []string{
				"#!/bin/bash",
				"#BSUB -J testjob",
			},
			wantBegin: false,
			wantEnd:   false,
			wantFail:  false,
		},
		{
			name: "begin with mail user",
			scriptLines: []string{
				"#!/bin/bash",
				"#BSUB -B",
				"#BSUB -u user@domain.org",
			},
			wantBegin:    true,
			wantEnd:      false,
			wantFail:     false,
			wantMailUser: "user@domain.org",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			scriptPath := filepath.Join(tmpDir, "test.sh")
			content := strings.Join(tt.scriptLines, "\n")
			if err := os.WriteFile(scriptPath, []byte(content), 0644); err != nil {
				t.Fatalf("Failed to create test script: %v", err)
			}

			specs, err := readSpecs(scriptPath)
			if err != nil {
				t.Fatalf("Failed to parse script: %v", err)
			}

			if specs.Control.EmailOnBegin != tt.wantBegin {
				t.Errorf("EmailOnBegin = %v; want %v", specs.Control.EmailOnBegin, tt.wantBegin)
			}
			if specs.Control.EmailOnEnd != tt.wantEnd {
				t.Errorf("EmailOnEnd = %v; want %v", specs.Control.EmailOnEnd, tt.wantEnd)
			}
			if specs.Control.EmailOnFail != tt.wantFail {
				t.Errorf("EmailOnFail = %v; want %v", specs.Control.EmailOnFail, tt.wantFail)
			}
			if specs.Control.MailUser != tt.wantMailUser {
				t.Errorf("MailUser = %q; want %q", specs.Control.MailUser, tt.wantMailUser)
			}
		})
	}
}

func TestLsfEmailScriptGeneration(t *testing.T) {
	tests := []struct {
		name         string
		emailOnBegin bool
		emailOnEnd   bool
		mailUser     string
		wantB        bool   // expect #BSUB -B
		wantN        bool   // expect #BSUB -N
		wantMailUser string // expected -u value (empty = not present)
	}{
		{
			name:         "begin and end with user",
			emailOnBegin: true,
			emailOnEnd:   true,
			mailUser:     "test@example.com",
			wantB:        true,
			wantN:        true,
			wantMailUser: "test@example.com",
		},
		{
			name:         "begin only",
			emailOnBegin: true,
			emailOnEnd:   false,
			wantB:        true,
			wantN:        false,
			wantMailUser: "",
		},
		{
			name:         "end only with user",
			emailOnBegin: false,
			emailOnEnd:   true,
			mailUser:     "user@domain.org",
			wantB:        false,
			wantN:        true,
			wantMailUser: "user@domain.org",
		},
		{
			name:         "no email notifications",
			emailOnBegin: false,
			emailOnEnd:   false,
			wantB:        false,
			wantN:        false,
			wantMailUser: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()

			jobSpec := &model.JobSpec{
				Name:    "test_job",
				Command: "echo 'test'",
				Specs: &model.ScriptSpecs{
					Control: model.RuntimeConfig{
						JobName:      "test_job",
						EmailOnBegin: tt.emailOnBegin,
						EmailOnEnd:   tt.emailOnEnd,
						MailUser:     tt.mailUser,
					},
					Spec: &model.ResourceSpec{
						CpusPerRank:  4,
						MemPerNodeMB: 8000,
						Time:         time.Hour,
					},
					RemainingFlags: []string{},
				},
			}

			scriptPath, err := writeScript(jobSpec, tmpDir)
			if err != nil {
				t.Fatalf("Failed to create script: %v", err)
			}

			content, err := os.ReadFile(scriptPath)
			if err != nil {
				t.Fatalf("Failed to read generated script: %v", err)
			}
			scriptContent := string(content)

			// Check -B directive
			if tt.wantB {
				if !strings.Contains(scriptContent, "#BSUB -B") {
					t.Errorf("Script missing #BSUB -B\nScript content:\n%s", scriptContent)
				}
			} else {
				if strings.Contains(scriptContent, "#BSUB -B") {
					t.Errorf("Script should not contain #BSUB -B\nScript content:\n%s", scriptContent)
				}
			}

			// Check -N directive
			if tt.wantN {
				if !strings.Contains(scriptContent, "#BSUB -N") {
					t.Errorf("Script missing #BSUB -N\nScript content:\n%s", scriptContent)
				}
			} else {
				if strings.Contains(scriptContent, "#BSUB -N\n") {
					t.Errorf("Script should not contain #BSUB -N\nScript content:\n%s", scriptContent)
				}
			}

			// Check -u directive
			if tt.wantMailUser != "" {
				expectedLine := "#BSUB -u " + tt.wantMailUser
				if !strings.Contains(scriptContent, expectedLine) {
					t.Errorf("Script missing expected line: %q\nScript content:\n%s", expectedLine, scriptContent)
				}
			} else {
				if strings.Contains(scriptContent, "#BSUB -u ") {
					t.Errorf("Script should not contain -u directive\nScript content:\n%s", scriptContent)
				}
			}
		})
	}
}

func TestLsfEmailRoundTrip(t *testing.T) {
	tmpDir := t.TempDir()

	originalScript := `#!/bin/bash
#BSUB -J email_test
#BSUB -n 8
#BSUB -M 16384
#BSUB -W 02:00
#BSUB -B
#BSUB -N
#BSUB -u roundtrip@example.com

echo "Running job"
`
	scriptPath := filepath.Join(tmpDir, "original.sh")
	if err := os.WriteFile(scriptPath, []byte(originalScript), 0644); err != nil {
		t.Fatalf("Failed to create test script: %v", err)
	}

	// Parse the original script
	specs, err := readSpecs(scriptPath)
	if err != nil {
		t.Fatalf("Failed to parse script: %v", err)
	}

	// Verify parsing
	if !specs.Control.EmailOnBegin || !specs.Control.EmailOnEnd {
		t.Errorf("Parsing failed: EmailOnBegin=%v, EmailOnEnd=%v",
			specs.Control.EmailOnBegin, specs.Control.EmailOnEnd)
	}
	if specs.Control.MailUser != "roundtrip@example.com" {
		t.Errorf("MailUser = %q; want %q", specs.Control.MailUser, "roundtrip@example.com")
	}
	if specs.Spec == nil {
		t.Fatal("Spec is nil; want non-nil")
	}
	if specs.Spec.Time != 2*time.Hour {
		t.Errorf("Time = %v; want 2h", specs.Spec.Time)
	}
	// No span: -n 8 → MPI free-dist (Ranks=8, CpusPerRank=1)
	if specs.Spec.Ranks != 8 {
		t.Errorf("Ranks = %d; want 8 (MPI free-dist)", specs.Spec.Ranks)
	}
	if specs.Spec.CpusPerRank != 1 {
		t.Errorf("CpusPerRank = %d; want 1 (MPI free-dist)", specs.Spec.CpusPerRank)
	}

	// Generate a new script from the parsed specs
	jobSpec := &model.JobSpec{
		Name:    "email_test",
		Command: "echo 'Running job'",
		Specs:   specs,
	}

	newScriptPath, err := writeScript(jobSpec, tmpDir)
	if err != nil {
		t.Fatalf("Failed to create script: %v", err)
	}

	content, err := os.ReadFile(newScriptPath)
	if err != nil {
		t.Fatalf("Failed to read generated script: %v", err)
	}
	scriptContent := string(content)

	// Verify the generated script contains the email directives
	if !strings.Contains(scriptContent, "#BSUB -B") {
		t.Errorf("Generated script missing -B directive:\n%s", scriptContent)
	}
	if !strings.Contains(scriptContent, "#BSUB -N") {
		t.Errorf("Generated script missing -N directive:\n%s", scriptContent)
	}
	if !strings.Contains(scriptContent, "#BSUB -u roundtrip@example.com") {
		t.Errorf("Generated script missing -u directive:\n%s", scriptContent)
	}

	// Verify NO duplicates
	bCount := strings.Count(scriptContent, "#BSUB -B")
	nCount := strings.Count(scriptContent, "#BSUB -N\n")
	uCount := strings.Count(scriptContent, "#BSUB -u ")
	if bCount != 1 {
		t.Errorf("Expected exactly 1 -B directive, found %d:\n%s", bCount, scriptContent)
	}
	if nCount != 1 {
		t.Errorf("Expected exactly 1 -N directive, found %d:\n%s", nCount, scriptContent)
	}
	if uCount != 1 {
		t.Errorf("Expected exactly 1 -u directive, found %d:\n%s", uCount, scriptContent)
	}
}

func TestLsfResourceParsing(t *testing.T) {
	tests := []struct {
		name      string
		lines     []string
		wantNcpus int
		wantMemMB int64
		wantTime  time.Duration
		wantGpu   *model.GpuSpec
	}{
		{
			name: "basic resources",
			lines: []string{
				"#!/bin/bash",
				"#BSUB -J testjob",
				"#BSUB -n 4",
				"#BSUB -M 8192",
				"#BSUB -W 01:30",
			},
			// no-span: -n=4 → Ranks=4 (MPI free-dist), CpusPerRank=1
			// -M passes through to RemainingFlags; no memory derived from it
			wantNcpus: 1,
			wantMemMB: 0,
			wantTime:  time.Hour + 30*time.Minute,
		},
		{
			name: "ncpus only",
			lines: []string{
				"#!/bin/bash",
				"#BSUB -n 16",
			},
			// no-span: -n=16 → Ranks=16 (MPI free-dist), CpusPerRank=1
			wantNcpus: 1,
		},
		{
			name: "walltime only",
			lines: []string{
				"#!/bin/bash",
				"#BSUB -W 04:00",
			},
			wantNcpus: 1, // default
			wantTime:  4 * time.Hour,
		},
		{
			name: "gpu directive",
			lines: []string{
				"#!/bin/bash",
				"#BSUB -n 8",
				`#BSUB -gpu "num=2:type=a100"`,
			},
			// no-span: -n=8 → Ranks=8 (MPI free-dist), CpusPerRank=1
			wantNcpus: 1,
			wantGpu:   &model.GpuSpec{Type: "a100", Count: 2},
		},
		{
			name: "gpu num only",
			lines: []string{
				"#!/bin/bash",
				`#BSUB -gpu "num=4"`,
			},
			wantNcpus: 1, // default
			wantGpu:   &model.GpuSpec{Type: "gpu", Count: 4},
		},
		{
			name: "rusage mem",
			lines: []string{
				"#!/bin/bash",
				"#BSUB -n 4",
				`#BSUB -R "rusage[mem=4096]"`,
			},
			// no-span: -n=4 → Ranks=4 (MPI free-dist), CpusPerRank=1, MemPerCpuMB=4096MB
			wantNcpus: 1,
			wantMemMB: 0, // per-node undetermined without RanksPerNode; MemPerCpuMB=4096MB
		},
		{
			name: "rusage ngpus_physical",
			lines: []string{
				"#!/bin/bash",
				"#BSUB -n 8",
				`#BSUB -R "rusage[ngpus_physical=2]"`,
			},
			// no-span: -n=8 → Ranks=8 (MPI free-dist), CpusPerRank=1
			wantNcpus: 1,
			wantGpu:   &model.GpuSpec{Type: "gpu", Count: 2},
		},
		{
			name: "full job script",
			lines: []string{
				"#!/bin/bash",
				"#BSUB -J myjob",
				"#BSUB -n 32",
				"#BSUB -M 65536",
				"#BSUB -W 12:00",
				"#BSUB -B",
				"#BSUB -N",
				"#BSUB -u user@example.com",
				`#BSUB -gpu "num=4:type=v100"`,
			},
			// no-span: -n=32 → Ranks=32 (MPI free-dist), CpusPerRank=1
			// -M passes through to RemainingFlags; no memory derived from it
			wantNcpus: 1,
			wantMemMB: 0,
			wantTime:  12 * time.Hour,
			wantGpu:   &model.GpuSpec{Type: "v100", Count: 4},
		},
		{
			name: "memory with MB suffix",
			lines: []string{
				"#!/bin/bash",
				"#BSUB -M 4096MB",
			},
			// -M passes through to RemainingFlags; no memory derived from it
			wantNcpus: 1, // default
			wantMemMB: 0,
		},
		{
			name: "memory with GB suffix",
			lines: []string{
				"#!/bin/bash",
				"#BSUB -M 8GB",
			},
			// -M passes through to RemainingFlags; no memory derived from it
			wantNcpus: 1, // default
			wantMemMB: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			scriptPath := filepath.Join(tmpDir, "test.sh")
			content := strings.Join(tt.lines, "\n")
			if err := os.WriteFile(scriptPath, []byte(content), 0644); err != nil {
				t.Fatalf("Failed to create test script: %v", err)
			}

			specs, err := readSpecs(scriptPath)
			if err != nil {
				t.Fatalf("Failed to parse script: %v", err)
			}

			if specs.Spec == nil {
				t.Fatal("Spec is nil; want non-nil")
			}
			if specs.Spec.CpusPerRank != tt.wantNcpus {
				t.Errorf("CpusPerRank = %d; want %d", specs.Spec.CpusPerRank, tt.wantNcpus)
			}
			if tt.wantMemMB > 0 && specs.Spec.GetMemPerNodeMB() != tt.wantMemMB {
				t.Errorf("GetMemPerNodeMB() = %d; want %d (MemPerCpuMB=%d MemPerNodeMB=%d)", specs.Spec.GetMemPerNodeMB(), tt.wantMemMB, specs.Spec.MemPerCpuMB, specs.Spec.MemPerNodeMB)
			}
			if tt.wantTime > 0 && specs.Spec.Time != tt.wantTime {
				t.Errorf("Time = %v; want %v", specs.Spec.Time, tt.wantTime)
			}
			if tt.wantGpu != nil {
				if specs.Spec.Gpu == nil {
					t.Fatal("Gpu is nil; want non-nil")
				}
				if specs.Spec.Gpu.Type != tt.wantGpu.Type {
					t.Errorf("Gpu.Type = %q; want %q", specs.Spec.Gpu.Type, tt.wantGpu.Type)
				}
				if specs.Spec.Gpu.Count != tt.wantGpu.Count {
					t.Errorf("Gpu.Count = %d; want %d", specs.Spec.Gpu.Count, tt.wantGpu.Count)
				}
			} else if specs.Spec.Gpu != nil {
				t.Errorf("Gpu = %+v; want nil", specs.Spec.Gpu)
			}
		})
	}
}

func TestLsfGpuParsing(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		wantType  string
		wantCount int
	}{
		{
			name:      "num only",
			input:     "num=2",
			wantType:  "gpu",
			wantCount: 2,
		},
		{
			name:      "num and type",
			input:     "num=4:type=a100",
			wantType:  "a100",
			wantCount: 4,
		},
		{
			name:      "num and type reversed order",
			input:     "type=v100:num=2",
			wantType:  "v100",
			wantCount: 2,
		},
		{
			name:      "single gpu",
			input:     "num=1:type=h100",
			wantType:  "h100",
			wantCount: 1,
		},
		{
			name:      "num with extra options",
			input:     "num=2:type=a100:mode=exclusive_process",
			wantType:  "a100",
			wantCount: 2,
		},
		{
			name:      "gmodel key (LSF native format)",
			input:     "num=4:gmodel=a100",
			wantType:  "a100",
			wantCount: 4,
		},
		{
			name:      "gmodel with extra options",
			input:     "num=2:gmodel=h100:mode=exclusive_process",
			wantType:  "h100",
			wantCount: 2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec := parseLsfGpuDirective(tt.input)
			if spec == nil {
				t.Fatal("parseLsfGpuDirective returned nil")
			}
			if spec.Type != tt.wantType {
				t.Errorf("Type = %q; want %q", spec.Type, tt.wantType)
			}
			if spec.Count != tt.wantCount {
				t.Errorf("Count = %d; want %d", spec.Count, tt.wantCount)
			}
		})
	}

	// Test empty string returns nil
	t.Run("empty string", func(t *testing.T) {
		spec := parseLsfGpuDirective("")
		if spec != nil {
			t.Errorf("Expected nil for empty string, got %+v", spec)
		}
	})
}

func TestLsfTimeFormatting(t *testing.T) {
	tests := []struct {
		input time.Duration
		want  string
	}{
		{time.Hour, "01:00"},
		{2*time.Hour + 30*time.Minute, "02:30"},
		{30 * time.Minute, "00:30"},
		{30 * time.Second, "00:01"},
		{90 * time.Second, "00:02"},
		{24 * time.Hour, "24:00"},
		{168 * time.Hour, "168:00"},
		{0, ""},
	}

	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			got := formatLsfTime(tt.input)
			if got != tt.want {
				t.Errorf("formatLsfTime(%v) = %q; want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestLsfRusageParsing(t *testing.T) {
	tests := []struct {
		name      string
		lines     []string
		wantMemMB int64
		wantGpu   *model.GpuSpec
	}{
		{
			name: "rusage mem and ngpus",
			lines: []string{
				"#!/bin/bash",
				`#BSUB -R "rusage[mem=8192,ngpus_physical=2]"`,
			},
			wantMemMB: 8192, // 8192 MB (bare number in rusage[] defaults to MB per LSF docs)
			wantGpu:   &model.GpuSpec{Type: "gpu", Count: 2},
		},
		{
			name: "rusage mem colon separated",
			lines: []string{
				"#!/bin/bash",
				`#BSUB -R "rusage[mem=4096:ngpus_physical=1]"`,
			},
			wantMemMB: 4096, // 4096 MB
			wantGpu:   &model.GpuSpec{Type: "gpu", Count: 1},
		},
		{
			name: "rusage with span",
			lines: []string{
				"#!/bin/bash",
				`#BSUB -R "span[hosts=1] rusage[mem=16384]"`,
			},
			wantMemMB: 16384, // 16384 MB
		},
		{
			name: "rusage ngpus shorthand",
			lines: []string{
				"#!/bin/bash",
				`#BSUB -R "rusage[ngpus=4]"`,
			},
			wantGpu: &model.GpuSpec{Type: "gpu", Count: 4},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			scriptPath := filepath.Join(tmpDir, "test.sh")
			content := strings.Join(tt.lines, "\n")
			if err := os.WriteFile(scriptPath, []byte(content), 0644); err != nil {
				t.Fatalf("Failed to create test script: %v", err)
			}

			specs, err := readSpecs(scriptPath)
			if err != nil {
				t.Fatalf("Failed to parse script: %v", err)
			}

			if specs.Spec == nil {
				t.Fatal("Spec is nil; want non-nil")
			}
			if tt.wantMemMB > 0 && specs.Spec.GetMemPerNodeMB() != tt.wantMemMB {
				t.Errorf("GetMemPerNodeMB() = %d; want %d (MemPerCpuMB=%d MemPerNodeMB=%d)", specs.Spec.GetMemPerNodeMB(), tt.wantMemMB, specs.Spec.MemPerCpuMB, specs.Spec.MemPerNodeMB)
			}
			if tt.wantGpu != nil {
				if specs.Spec.Gpu == nil {
					t.Fatal("Gpu is nil; want non-nil")
				}
				if specs.Spec.Gpu.Type != tt.wantGpu.Type {
					t.Errorf("Gpu.Type = %q; want %q", specs.Spec.Gpu.Type, tt.wantGpu.Type)
				}
				if specs.Spec.Gpu.Count != tt.wantGpu.Count {
					t.Errorf("Gpu.Count = %d; want %d", specs.Spec.Gpu.Count, tt.wantGpu.Count)
				}
			} else if specs.Spec.Gpu != nil {
				t.Errorf("Gpu = %+v; want nil", specs.Spec.Gpu)
			}
		})
	}
}

func TestLsfSpanHostsParsing(t *testing.T) {
	tests := []struct {
		name             string
		lines            []string
		wantUnparsed     bool // true = expect Spec == nil (unparsed)
		wantNodes        int  // 0 = don't check
		wantNodesZero    bool // true = assert Nodes == 0 (no-span: no span emitted)
		wantRanksPerNode int  // 0 = don't check
		wantRanks        int  // 0 = don't check
		wantCpusPerRank  int  // 0 = don't check
	}{
		{
			name: "span hosts=1: single-node OpenMP",
			lines: []string{
				"#!/bin/bash",
				"#BSUB -n 4",
				`#BSUB -R "span[hosts=1]"`,
			},
			wantNodes:        1,
			wantRanksPerNode: 1,
			wantRanks:        1, // OpenMP: 1 MPI rank
			wantCpusPerRank:  4,
		},
		{
			name: "span ptile=4: pure MPI, 16 total tasks → 4 nodes",
			lines: []string{
				"#!/bin/bash",
				"#BSUB -n 16",
				`#BSUB -R "span[ptile=4]"`,
			},
			wantNodes:        4,
			wantRanksPerNode: 4,
			wantRanks:        16,
			wantCpusPerRank:  1, // pure MPI: single-threaded tasks
		},
		{
			name: "span ptile=4 affinity[core(8)]: MPI+OpenMP",
			lines: []string{
				"#!/bin/bash",
				"#BSUB -n 16",
				`#BSUB -R "span[ptile=4] affinity[core(8)]"`,
			},
			wantNodes:        4,
			wantRanksPerNode: 4,
			wantRanks:        16,
			wantCpusPerRank:  8,
		},
		{
			name: "span ptile non-divisible: uses ceiling for node count",
			lines: []string{
				"#!/bin/bash",
				"#BSUB -n 10",
				`#BSUB -R "span[ptile=3]"`,
			},
			wantNodes:        4, // ceiling(10/3) = 4
			wantRanksPerNode: 3,
			wantRanks:        10,
			wantCpusPerRank:  1, // pure MPI (no affinity)
		},
		{
			name: "span ptile with rusage",
			lines: []string{
				"#!/bin/bash",
				"#BSUB -n 8",
				`#BSUB -R "span[ptile=4] rusage[mem=8192]"`,
			},
			wantNodes:        2,
			wantRanksPerNode: 4,
			wantRanks:        8,
			wantCpusPerRank:  1, // pure MPI (no affinity)
		},
		{
			name: "span hosts=1 affinity[core(T)]: hybrid single-node",
			lines: []string{
				"#!/bin/bash",
				"#BSUB -n 4",
				`#BSUB -R "span[hosts=1] affinity[core(8)]"`,
			},
			wantNodes:        1,
			wantRanksPerNode: 4, // 4 processes on 1 node
			wantRanks:        4, // -n 4 = 4 processes
			wantCpusPerRank:  8, // affinity[core(8)] = 8 cores per process
		},
		{
			name: "span hosts=1 on separate -R line",
			lines: []string{
				"#!/bin/bash",
				"#BSUB -n 32",
				`#BSUB -R "span[hosts=1]"`,
				`#BSUB -R "rusage[mem=16384]"`,
			},
			wantNodes:        1,
			wantRanksPerNode: 1,
			wantRanks:        1, // OpenMP: 1 MPI rank
			wantCpusPerRank:  32,
		},
		{
			name: "span hosts>1 is ignored (warns): falls back to no-span MPI",
			lines: []string{
				"#!/bin/bash",
				"#BSUB -n 8",
				`#BSUB -R "span[hosts=4]"`,
			},
			wantNodesZero:   true, // no-span: Nodes=0, free distribution
			wantRanks:       8,    // -n = total tasks
			wantCpusPerRank: 1,    // pure MPI: one thread per task
		},
		{
			name: "no span directive: free-distribution MPI",
			lines: []string{
				"#!/bin/bash",
				"#BSUB -n 16",
				`#BSUB -R "rusage[mem=4096]"`,
			},
			wantNodesZero:   true, // no-span: Nodes=0, free distribution
			wantRanks:       16,   // -n = total tasks
			wantCpusPerRank: 1,    // pure MPI: one thread per task
		},
		{
			name: "no resource directives at all",
			lines: []string{
				"#!/bin/bash",
				"#BSUB -J testjob",
			},
			wantNodes:        0, // unparsed
			wantRanksPerNode: 0, // unparsed
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			scriptPath := filepath.Join(tmpDir, "test.sh")
			content := strings.Join(tt.lines, "\n")
			if err := os.WriteFile(scriptPath, []byte(content), 0644); err != nil {
				t.Fatalf("Failed to create test script: %v", err)
			}

			specs, err := readSpecs(scriptPath)
			if err != nil {
				t.Fatalf("Failed to parse script: %v", err)
			}

			if tt.wantUnparsed {
				if specs.Spec != nil {
					t.Errorf("Spec = %+v; want nil (unparsed)", specs.Spec)
				}
				return
			}

			if specs.Spec == nil {
				t.Fatal("Spec is nil; want non-nil")
			}
			if tt.wantNodesZero {
				if specs.Spec.Nodes != 0 {
					t.Errorf("Nodes = %d; want 0 (no-span)", specs.Spec.Nodes)
				}
			} else if tt.wantNodes > 0 {
				if specs.Spec.Nodes != tt.wantNodes {
					t.Errorf("Nodes = %d; want %d", specs.Spec.Nodes, tt.wantNodes)
				}
			}
			if tt.wantRanksPerNode > 0 && specs.Spec.RanksPerNode != tt.wantRanksPerNode {
				t.Errorf("RanksPerNode = %d; want %d", specs.Spec.RanksPerNode, tt.wantRanksPerNode)
			}
			if tt.wantRanks > 0 && specs.Spec.Ranks != tt.wantRanks {
				t.Errorf("Ranks = %d; want %d", specs.Spec.Ranks, tt.wantRanks)
			}
			if tt.wantCpusPerRank > 0 && specs.Spec.CpusPerRank != tt.wantCpusPerRank {
				t.Errorf("CpusPerRank = %d; want %d", specs.Spec.CpusPerRank, tt.wantCpusPerRank)
			}
		})
	}
}

func TestLsfScriptGenerationNodesCpus(t *testing.T) {
	tests := []struct {
		name      string
		specs     *model.ScriptSpecs
		wantSpan  string // expected span[...] content
		wantNcpus string // expected -n N line
	}{
		{
			name: "single-node OpenMP",
			specs: &model.ScriptSpecs{
				Spec:           &model.ResourceSpec{CpusPerRank: 4, Nodes: 1, RanksPerNode: 1},
				RemainingFlags: []string{},
			},
			wantSpan:  `span[hosts=1]`,
			wantNcpus: "#BSUB -n 4",
		},
		{
			name: "pure MPI: 4 nodes × 8 tasks/node = 32 total",
			specs: &model.ScriptSpecs{
				Spec:           &model.ResourceSpec{Nodes: 4, RanksPerNode: 8, CpusPerRank: 1},
				RemainingFlags: []string{},
			},
			wantSpan:  `span[ptile=8]`,
			wantNcpus: "#BSUB -n 32",
		},
		{
			name: "MPI+OpenMP: 4 nodes × 4 tasks/node × 8 threads",
			specs: &model.ScriptSpecs{
				Spec:           &model.ResourceSpec{Nodes: 4, RanksPerNode: 4, CpusPerRank: 8},
				RemainingFlags: []string{},
			},
			wantSpan:  `span[ptile=4] affinity[core(8)]`,
			wantNcpus: "#BSUB -n 16",
		},
		{
			name: "explicit Ranks used in -n output",
			specs: &model.ScriptSpecs{
				Spec:           &model.ResourceSpec{Ranks: 16, Nodes: 4, RanksPerNode: 4},
				RemainingFlags: []string{},
			},
			wantSpan:  `span[ptile=4]`,
			wantNcpus: "#BSUB -n 16",
		},
		{
			name: "single-node from Ncpus field only",
			specs: &model.ScriptSpecs{
				Spec:           &model.ResourceSpec{CpusPerRank: 8, Nodes: 1},
				RemainingFlags: []string{},
			},
			wantSpan:  `span[hosts=1]`,
			wantNcpus: "#BSUB -n 8",
		},
		{
			name: "rusage preserved alongside new span",
			specs: &model.ScriptSpecs{
				Spec:           &model.ResourceSpec{Nodes: 3, RanksPerNode: 4, CpusPerRank: 1},
				RemainingFlags: []string{`-R "rusage[mem=4096]"`},
			},
			wantSpan:  `span[ptile=4]`,
			wantNcpus: "#BSUB -n 12",
		},
		{
			name: "free-dist pure MPI: Ranks set, RanksPerNode=0",
			specs: &model.ScriptSpecs{
				Spec:           &model.ResourceSpec{Ranks: 14, CpusPerRank: 1},
				RemainingFlags: []string{},
			},
			wantSpan:  "", // no span[ptile=] emitted
			wantNcpus: "#BSUB -n 14",
		},
		{
			name: "free-dist hybrid: Ranks set, CpusPerRank>1, RanksPerNode=0",
			specs: &model.ScriptSpecs{
				Spec:           &model.ResourceSpec{Ranks: 14, CpusPerRank: 4},
				RemainingFlags: []string{},
			},
			wantSpan:  "affinity[core(4)]",
			wantNcpus: "#BSUB -n 14",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()

			jobSpec := &model.JobSpec{
				Name:    "test_job",
				Command: "echo 'test'",
				Specs:   tt.specs,
			}

			scriptPath, err := writeScript(jobSpec, tmpDir)
			if err != nil {
				t.Fatalf("Failed to create script: %v", err)
			}

			content, err := os.ReadFile(scriptPath)
			if err != nil {
				t.Fatalf("Failed to read generated script: %v", err)
			}
			scriptContent := string(content)

			// Check span directive (empty wantSpan means assert span[ptile= is absent)
			if tt.wantSpan == "" {
				if strings.Contains(scriptContent, "span[ptile=") {
					t.Errorf("Script contains unexpected span[ptile=]\nScript:\n%s", scriptContent)
				}
			} else if !strings.Contains(scriptContent, tt.wantSpan) {
				t.Errorf("Script missing expected span: %q\nScript:\n%s", tt.wantSpan, scriptContent)
			}

			// Check -n directive
			if !strings.Contains(scriptContent, tt.wantNcpus) {
				t.Errorf("Script missing expected -n: %q\nScript:\n%s", tt.wantNcpus, scriptContent)
			}

			// Verify no duplicate -n directives
			nCount := strings.Count(scriptContent, "#BSUB -n ")
			if nCount != 1 {
				t.Errorf("#BSUB -n appears %d times; want 1\nScript:\n%s", nCount, scriptContent)
			}
		})
	}
}

func TestLsfScriptGenerationGpu(t *testing.T) {
	tests := []struct {
		name       string
		gpu        *model.GpuSpec
		wantLine   string // expected in output; empty means assert absent
		wantAbsent string // must NOT appear in output
		wantCount  int    // expected occurrence count of wantLine (0 = use absent check)
	}{
		{
			name:       "no GPU",
			gpu:        nil,
			wantLine:   "",
			wantAbsent: "#BSUB -gpu",
		},
		{
			name:       "GPU count only (generic type)",
			gpu:        &model.GpuSpec{Type: "gpu", Count: 2},
			wantLine:   `#BSUB -gpu "num=2"`,
			wantAbsent: "gmodel=",
			wantCount:  1,
		},
		{
			name:      "GPU with model type",
			gpu:       &model.GpuSpec{Type: "a100", Count: 4},
			wantLine:  `#BSUB -gpu "num=4:gmodel=a100"`,
			wantCount: 1,
		},
		{
			name:      "GPU with type — no duplicate",
			gpu:       &model.GpuSpec{Type: "h100", Count: 1},
			wantLine:  `#BSUB -gpu "num=1:gmodel=h100"`,
			wantCount: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()

			jobSpec := &model.JobSpec{
				Name:    "test_gpu",
				Command: "echo 'test'",
				Specs: &model.ScriptSpecs{
					Spec:           &model.ResourceSpec{CpusPerRank: 4, Gpu: tt.gpu},
					RemainingFlags: []string{},
				},
			}

			scriptPath, err := writeScript(jobSpec, tmpDir)
			if err != nil {
				t.Fatalf("writeScript failed: %v", err)
			}
			content, err := os.ReadFile(scriptPath)
			if err != nil {
				t.Fatalf("Failed to read script: %v", err)
			}
			scriptContent := string(content)

			if tt.wantAbsent != "" && strings.Contains(scriptContent, tt.wantAbsent) {
				t.Errorf("Script contains unexpected %q\nScript:\n%s", tt.wantAbsent, scriptContent)
			}
			if tt.wantLine != "" {
				if !strings.Contains(scriptContent, tt.wantLine) {
					t.Errorf("Script missing %q\nScript:\n%s", tt.wantLine, scriptContent)
				}
				if tt.wantCount > 0 {
					n := strings.Count(scriptContent, tt.wantLine)
					if n != tt.wantCount {
						t.Errorf("%q appears %d times; want %d\nScript:\n%s", tt.wantLine, n, tt.wantCount, scriptContent)
					}
				}
			}
		})
	}
}

func TestLsfScriptGenerationMem(t *testing.T) {
	lsfSite(t, true)
	tests := []struct {
		name       string
		spec       *model.ResourceSpec
		wantLine   string
		wantAbsent string
	}{
		{
			name:       "no memory",
			spec:       &model.ResourceSpec{Nodes: 1, CpusPerRank: 4},
			wantAbsent: "rusage[mem=",
		},
		{
			name: "MemPerNodeMB only — OpenMP",
			spec: &model.ResourceSpec{Nodes: 1, CpusPerRank: 8, MemPerNodeMB: 16384},
			// slotsPerNode = CpusPerRank = 8; per-slot = 16384/8 = 2048
			wantLine: `#BSUB -R "span[hosts=1] rusage[mem=2048MB]"`,
		},
		{
			name: "MemPerCpuMB only — OpenMP (single node)",
			spec: &model.ResourceSpec{Nodes: 1, CpusPerRank: 8, MemPerCpuMB: 2048},
			// cpuPerSlot = 1 (not hybrid); rusage_mem = 2048
			wantLine: `#BSUB -R "span[hosts=1] rusage[mem=2048MB]"`,
		},
		{
			name: "MemPerCpuMB only — pure MPI",
			spec: &model.ResourceSpec{Nodes: 2, RanksPerNode: 4, CpusPerRank: 1, MemPerCpuMB: 4096},
			// cpuPerSlot = 1 (CpusPerRank <= 1); rusage_mem = 4096
			wantLine: `#BSUB -R "span[ptile=4] rusage[mem=4096MB]"`,
		},
		{
			name: "MemPerCpuMB only — hybrid MPI+OpenMP",
			spec: &model.ResourceSpec{Nodes: 2, RanksPerNode: 4, CpusPerRank: 4, MemPerCpuMB: 1024},
			// cpuPerSlot = CpusPerRank = 4; rusage_mem = 1024*4 = 4096
			wantLine: `#BSUB -R "span[ptile=4] affinity[core(4)] rusage[mem=4096MB]"`,
		},
		{
			name: "MemPerCpuMB — hybrid single-node (Ranks=RanksPerNode=Nodes=1 forced via Nodes=1)",
			// Nodes=1, RanksPerNode=4, CpusPerRank=8 → isMPI=true, RanksPerNode>0 → ptile path
			spec: &model.ResourceSpec{Nodes: 1, RanksPerNode: 4, CpusPerRank: 8, MemPerCpuMB: 512},
			// cpuPerSlot = 8; rusage_mem = 512*8 = 4096 MB per slot
			wantLine: `#BSUB -R "span[ptile=4] affinity[core(8)] rusage[mem=4096MB]"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()

			jobSpec := &model.JobSpec{
				Name:    "test_mem",
				Command: "echo 'test'",
				Specs: &model.ScriptSpecs{
					Spec:           tt.spec,
					RemainingFlags: []string{},
				},
			}

			scriptPath, err := writeScript(jobSpec, tmpDir)
			if err != nil {
				t.Fatalf("writeScript failed: %v", err)
			}
			content, err := os.ReadFile(scriptPath)
			if err != nil {
				t.Fatalf("Failed to read script: %v", err)
			}
			scriptContent := string(content)

			if tt.wantAbsent != "" && strings.Contains(scriptContent, tt.wantAbsent) {
				t.Errorf("Script contains unexpected %q\nScript:\n%s", tt.wantAbsent, scriptContent)
			}
			if tt.wantLine != "" && !strings.Contains(scriptContent, tt.wantLine) {
				t.Errorf("Script missing %q\nScript:\n%s", tt.wantLine, scriptContent)
			}
		})
	}
}

func TestLsfScriptGenerationMemLimit(t *testing.T) {
	// -M is emitted only when the site enforces memory,
	// at 10% above the memory of a slot.
	spec := &model.ResourceSpec{Nodes: 1, CpusPerRank: 4, MemPerCpuMB: 1000}
	// per-slot = 1000 MB (OpenMP, cpuPerSlot=1); -M = ceil(1000*1.1) = 1100 MB

	makeScript := func(t *testing.T) string {
		t.Helper()
		tmpDir := t.TempDir()
		jobSpec := &model.JobSpec{
			Name:    "memlimit_test",
			Command: "echo test",
			Specs:   &model.ScriptSpecs{Spec: spec, RemainingFlags: []string{}},
		}
		scriptPath, err := writeScript(jobSpec, tmpDir)
		if err != nil {
			t.Fatalf("writeScript failed: %v", err)
		}
		content, err := os.ReadFile(scriptPath)
		if err != nil {
			t.Fatalf("Failed to read script: %v", err)
		}
		return string(content)
	}

	t.Run("no enforcement — no -M emitted", func(t *testing.T) {
		t.Setenv("LSB_MEMLIMIT_ENFORCE", "")
		t.Setenv("LSB_JOB_MEMLIMIT", "")
		t.Setenv("LSB_RESOURCE_ENFORCE", "")
		script := makeScript(t)
		if strings.Contains(script, "#BSUB -M ") {
			t.Errorf("expected no -M directive without enforcement, got:\n%s", script)
		}
	})

	t.Run("LSB_MEMLIMIT_ENFORCE=y — -M emitted at 110%%", func(t *testing.T) {
		t.Setenv("LSB_MEMLIMIT_ENFORCE", "y")
		t.Setenv("LSB_JOB_MEMLIMIT", "")
		t.Setenv("LSB_RESOURCE_ENFORCE", "")
		script := makeScript(t)
		if !strings.Contains(script, "#BSUB -M 1100MB") {
			t.Errorf("expected '#BSUB -M 1100MB', got:\n%s", script)
		}
	})

	t.Run("LSB_JOB_MEMLIMIT=y — -M emitted as per-job total at 110%%", func(t *testing.T) {
		t.Setenv("LSB_MEMLIMIT_ENFORCE", "")
		t.Setenv("LSB_JOB_MEMLIMIT", "y")
		t.Setenv("LSB_RESOURCE_ENFORCE", "")
		script := makeScript(t)
		// OpenMP: totalSlots = CpusPerRank = 4; mBase = 1000*4 = 4000; mLimit = ceil(4400) = 4400
		if !strings.Contains(script, "#BSUB -M 4400MB") {
			t.Errorf("expected '#BSUB -M 4400MB' (per-job total), got:\n%s", script)
		}
	})

	t.Run("LSB_RESOURCE_ENFORCE=memory — -M emitted at 110%%", func(t *testing.T) {
		t.Setenv("LSB_MEMLIMIT_ENFORCE", "")
		t.Setenv("LSB_JOB_MEMLIMIT", "")
		t.Setenv("LSB_RESOURCE_ENFORCE", "memory")
		script := makeScript(t)
		if !strings.Contains(script, "#BSUB -M 1100MB") {
			t.Errorf("expected '#BSUB -M 1100MB', got:\n%s", script)
		}
	})
}

func TestLsfMemPerCpuRoundTrip(t *testing.T) {
	lsfSite(t, true)
	tests := []struct {
		name     string
		script   string
		wantLine string
	}{
		{
			name:   "OpenMP: rusage mem round-trips via MemPerCpuMB",
			script: "#!/bin/bash\n#BSUB -J rt_openmp\n#BSUB -n 8\n#BSUB -R \"span[hosts=1] rusage[mem=4096MB]\"\necho hello\n",
			// parsed: singleNode+no-affinity → CpusPerRank=8, Ranks=1; MemPerCpuMB=4096 (slot=core)
			// generated: cpuPerSlot=1 (isMPI=false) → rusage[mem=4096MB]
			wantLine: `#BSUB -R "span[hosts=1] rusage[mem=4096MB]"`,
		},
		{
			name:   "Hybrid single-node: rusage per slot (=per process) round-trips",
			script: "#!/bin/bash\n#BSUB -J rt_hybrid_sn\n#BSUB -n 4\n#BSUB -R \"span[hosts=1] affinity[core(8)] rusage[mem=8192MB]\"\necho hello\n",
			// parsed: singleNode+affinity(8) → Ranks=4, RanksPerNode=4, CpusPerRank=8
			//         MemPerCpuMB = 8192/8 = 1024 (per core)
			// generated: isMPI=true, RanksPerNode=4 → span[ptile=4]; cpuPerSlot=8 → rusage[mem=8192MB]
			wantLine: `#BSUB -R "span[ptile=4] affinity[core(8)] rusage[mem=8192MB]"`,
		},
		{
			name:   "Pure MPI: rusage mem round-trips via MemPerCpuMB",
			script: "#!/bin/bash\n#BSUB -J rt_mpi\n#BSUB -n 16\n#BSUB -R \"span[ptile=4] rusage[mem=2048MB]\"\necho hello\n",
			// parsed: MemPerCpuMB=2048 (rusage/cpt=1), Ranks=16, RanksPerNode=4, Nodes=4
			// generated: cpuPerSlot=1 → rusage[mem=2048MB]
			wantLine: `#BSUB -R "span[ptile=4] rusage[mem=2048MB]"`,
		},
		{
			name:   "Hybrid MPI+OpenMP: rusage mem round-trips via MemPerCpuMB",
			script: "#!/bin/bash\n#BSUB -J rt_hybrid\n#BSUB -n 8\n#BSUB -R \"span[ptile=4] affinity[core(4)] rusage[mem=4096MB]\"\necho hello\n",
			// parsed: MemPerCpuMB=4096/4=1024, CpusPerRank=4, RanksPerNode=4, Ranks=8, Nodes=2
			// generated: cpuPerSlot=4 → rusage_mem=1024*4=4096MB
			wantLine: `#BSUB -R "span[ptile=4] affinity[core(4)] rusage[mem=4096MB]"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()

			scriptPath := filepath.Join(tmpDir, "original.sh")
			if err := os.WriteFile(scriptPath, []byte(tt.script), 0644); err != nil {
				t.Fatalf("Write original script: %v", err)
			}

			specs, err := readSpecs(scriptPath)
			if err != nil {
				t.Fatalf("readSpecs: %v", err)
			}
			if specs.Spec == nil {
				t.Fatal("Spec is nil")
			}
			if specs.Spec.MemPerCpuMB == 0 {
				t.Errorf("Expected MemPerCpuMB > 0 after parsing, got 0 (MemPerNodeMB=%d)",
					specs.Spec.MemPerNodeMB)
			}

			jobSpec := &model.JobSpec{
				Name:    "rt_test",
				Command: "echo hello",
				Specs:   specs,
			}
			newPath, err := writeScript(jobSpec, tmpDir)
			if err != nil {
				t.Fatalf("writeScript: %v", err)
			}
			content, err := os.ReadFile(newPath)
			if err != nil {
				t.Fatalf("Read generated script: %v", err)
			}
			scriptContent := string(content)

			if !strings.Contains(scriptContent, tt.wantLine) {
				t.Errorf("Generated script missing %q\nScript:\n%s", tt.wantLine, scriptContent)
			}
		})
	}
}

func TestLsfScriptPreservesRusageWithSpan(t *testing.T) {
	tmpDir := t.TempDir()

	jobSpec := &model.JobSpec{
		Name:    "test_job",
		Command: "echo 'test'",
		Specs: &model.ScriptSpecs{
			Spec:           &model.ResourceSpec{RanksPerNode: 4, Nodes: 2},
			RemainingFlags: []string{`-R "rusage[mem=4096]"`},
		},
	}

	scriptPath, err := writeScript(jobSpec, tmpDir)
	if err != nil {
		t.Fatalf("Failed to create script: %v", err)
	}

	content, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatalf("Failed to read script: %v", err)
	}
	scriptContent := string(content)

	// Rusage should be preserved in the RemainingFlags as written
	if !strings.Contains(scriptContent, "rusage[mem=4096]") {
		t.Errorf("Script should preserve rusage\nScript:\n%s", scriptContent)
	}

	// Span should be regenerated as ptile (multi-node MPI)
	if !strings.Contains(scriptContent, `span[ptile=4]`) {
		t.Errorf("Script should contain regenerated span[ptile=4]\nScript:\n%s", scriptContent)
	}
}

func TestLsfNodeTaskRoundTrip(t *testing.T) {

	// Create a script with span[ptile=4] and -n 16 → 4 nodes × 4 tasks/node
	lines := []string{
		"#!/bin/bash",
		"#BSUB -J roundtrip_test",
		"#BSUB -n 16",
		`#BSUB -R "span[ptile=4]"`,
		"#BSUB -W 02:00",
		"echo hello",
	}
	tmpFile := filepath.Join(t.TempDir(), "input.sh")
	os.WriteFile(tmpFile, []byte(strings.Join(lines, "\n")), 0644)

	// Parse
	specs, err := readSpecs(tmpFile)
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if specs.Spec == nil {
		t.Fatal("Spec is nil; want non-nil")
	}
	if specs.Spec.Nodes != 4 {
		t.Fatalf("parse Nodes = %d; want 4", specs.Spec.Nodes)
	}
	if specs.Spec.RanksPerNode != 4 {
		t.Fatalf("parse RanksPerNode = %d; want 4", specs.Spec.RanksPerNode)
	}
	if specs.Spec.Ranks != 16 {
		t.Fatalf("parse Ranks = %d; want 16", specs.Spec.Ranks)
	}

	// Generate
	outputDir := t.TempDir()
	jobSpec := &model.JobSpec{
		Name:    "roundtrip_test",
		Command: "echo hello",
		Specs:   specs,
	}
	scriptPath, err := writeScript(jobSpec, outputDir)
	if err != nil {
		t.Fatalf("generate failed: %v", err)
	}

	// Re-parse generated script
	specs2, err := readSpecs(scriptPath)
	if err != nil {
		t.Fatalf("re-parse failed: %v", err)
	}
	if specs2.Spec == nil {
		t.Fatal("specs2.Spec is nil; want non-nil")
	}
	if specs2.Spec.Nodes != 4 {
		t.Errorf("round-trip Nodes = %d; want 4", specs2.Spec.Nodes)
	}
	if specs2.Spec.RanksPerNode != 4 {
		t.Errorf("round-trip RanksPerNode = %d; want 4", specs2.Spec.RanksPerNode)
	}
	if specs2.Spec.Ranks != 16 {
		t.Errorf("round-trip Ranks = %d; want 16", specs2.Spec.Ranks)
	}

	// Check no duplicates in generated script
	content, _ := os.ReadFile(scriptPath)
	script := string(content)
	if strings.Count(script, "span[ptile=") != 1 {
		t.Error("span[ptile=] should appear exactly once")
	}
	if strings.Count(script, "#BSUB -n ") != 1 {
		t.Error("#BSUB -n should appear exactly once")
	}
}

func TestLsfReadsAScript(t *testing.T) {
	tmpDir := t.TempDir()

	script := `#!/bin/bash
#BSUB -J testjob
#BSUB -n 4
#BSUB -M 8GB
#BSUB -W 02:00
#BSUB -B
#BSUB -N
#BSUB -u user@example.com

echo "Running job"
`
	scriptPath := filepath.Join(tmpDir, "test.sh")
	if err := os.WriteFile(scriptPath, []byte(script), 0644); err != nil {
		t.Fatalf("Failed to create test script: %v", err)
	}

	specs, err := readSpecs(scriptPath)
	if err != nil {
		t.Fatalf("readSpecs failed: %v", err)
	}

	if specs.Spec == nil {
		t.Fatal("Spec is nil; want non-nil")
	}
	// No span: -n 4 → MPI free-dist (Ranks=4, CpusPerRank=1)
	if specs.Spec.Ranks != 4 {
		t.Errorf("Ranks = %d; want 4 (MPI free-dist)", specs.Spec.Ranks)
	}
	if specs.Spec.CpusPerRank != 1 {
		t.Errorf("CpusPerRank = %d; want 1 (MPI free-dist)", specs.Spec.CpusPerRank)
	}
	// -M passes through to RemainingFlags; no memory derived from it
	if specs.Spec.MemPerCpuMB != 0 {
		t.Errorf("MemPerCpuMB = %d; want 0 (-M is a ulimit, not a scheduling reservation)", specs.Spec.MemPerCpuMB)
	}
	if specs.Spec.Time != 2*time.Hour {
		t.Errorf("Time = %v; want 2h", specs.Spec.Time)
	}
	if !specs.Control.EmailOnBegin {
		t.Error("EmailOnBegin should be true")
	}
	if !specs.Control.EmailOnEnd {
		t.Error("EmailOnEnd should be true")
	}
	if specs.Control.MailUser != "user@example.com" {
		t.Errorf("MailUser = %q; want %q", specs.Control.MailUser, "user@example.com")
	}
	// -M passes through to RemainingFlags (it is a limit/ulimit, not an allocation directive)
	if len(specs.RemainingFlags) != 1 || specs.RemainingFlags[0] != "-M 8GB" {
		t.Errorf("RemainingFlags = %v; want [\"-M 8GB\"]", specs.RemainingFlags)
	}
}

func TestLsfJobResources(t *testing.T) {

	t.Run("not in job", func(t *testing.T) {
		testenv.ClearJobEnvFor(t)
		if res := Kind.Resources(); res != nil {
			t.Fatalf("expected nil, got %+v", res)
		}
	})

	// LSF gives no CPUs of one rank and no memory.
	t.Run("only the GPUs are read", func(t *testing.T) {
		testenv.ClearJobEnvFor(t)
		t.Setenv("LSB_JOBID", "99999")
		t.Setenv("LSB_DJOB_NUMPROC", "32")
		t.Setenv("CUDA_VISIBLE_DEVICES", "0")

		res := Kind.Resources()
		if res == nil || res.Ranks != 0 || res.CpusPerRank != 0 || res.MemPerNodeMB != 0 || res.MemPerCpuMB != 0 {
			t.Fatalf("res = %+v; want no CPUs, ranks or memory", res)
		}
		if res.Gpu == nil || res.Gpu.Count != 1 {
			t.Errorf("Gpu = %+v; want 1", res.Gpu)
		}
	})
}

func TestParseLshostsResources(t *testing.T) {
	out := `HOST_NAME  type    model       cpuf ncpus maxmem maxswp server RESOURCES
node01     X86_64  Intel_Xeon  60.0    32  31.9G      -    Yes (mg)
node02     X86_64  Intel_Xeon  60.0    64 251.6G      -    Yes (mg)
node03     X86_64  Intel_Xeon  60.0     -      -      -    Yes ()
`
	cpus, memMB := parseLshostsResources(out)
	if cpus != 64 {
		t.Errorf("cpus = %d, want 64", cpus)
	}
	if memMB != 257638 { // 251.6 GB
		t.Errorf("memory = %d MB, want 257638", memMB)
	}
}

func TestParseLshostsGpuCountsEveryRowOfAHost(t *testing.T) {
	const out = `HOST_NAME   gpu_id       gpu_model   gpu_driver   gpu_factor      numa_id       vendor          mig
ma1gpu04         0         TeslaT4    590.48.01          7.5            0       Nvidia            N
                 1         TeslaT4    590.48.01          7.5            1       Nvidia            N
ma1gpu03         0       NVIDIAA40    590.48.01          8.6            1       Nvidia            N
ma1gpu05         0         TeslaT4    590.48.01          7.5            0       Nvidia            N
                 1         TeslaT4    590.48.01          7.5            1       Nvidia            N
`
	want := []model.GpuInfo{{Type: "TeslaT4", Total: 4, Available: 4}, {Type: "NVIDIAA40", Total: 1, Available: 1}}
	if got := parseLshostsGpu(out); !slices.Equal(got, want) {
		t.Errorf("GPUs = %+v, want %+v", got, want)
	}
	none := "lshosts: Waiting for LIM to collect GPU resource usage values or no hosts with GPU devices are detected.\n"
	if got := parseLshostsGpu(none); len(got) != 0 {
		t.Errorf("GPUs = %+v, want none", got)
	}
}

func TestParseLsfHostMemoryMB(t *testing.T) {
	tests := map[string]int64{
		"31.9G":  32665,
		"65536M": 65536,
		"64GB":   65536,
		"262144": 256, // a bare number is KB
		"1.5T":   1572864,
		"  8G  ": 8192,
	}
	for in, want := range tests {
		got, err := parseLsfHostMemoryMB(in)
		if err != nil || got != want {
			t.Errorf("parseLsfHostMemoryMB(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "-", "lots"} {
		if _, err := parseLsfHostMemoryMB(bad); err == nil {
			t.Errorf("parseLsfHostMemoryMB(%q) succeeded, want an error", bad)
		}
	}

	t.Setenv("LSF_UNIT_FOR_LIMITS", "M")
	if got, _ := parseLsfHostMemoryMB("4096"); got != 4096 {
		t.Errorf("bare number with LSF_UNIT_FOR_LIMITS=M = %d, want 4096", got)
	}
}

// bsub -W is [hours:]minutes.
func TestParseLsfRunLimit(t *testing.T) {
	for in, want := range map[string]time.Duration{"90": 90 * time.Minute, "1:30": 90 * time.Minute, "02:00": 2 * time.Hour} {
		if got, err := parseLsfRunLimit(in); err != nil || got != want {
			t.Errorf("parseLsfRunLimit(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "1:2:3", "2h", "-5"} {
		if _, err := parseLsfRunLimit(in); err == nil {
			t.Errorf("parseLsfRunLimit(%q) is not an error", in)
		}
	}
}

// bsub gets each argument whole, a dependency condition included, and reads the script from its stdin.
func TestLsfSubmitKeepsArgumentsWhole(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "lsf (v2) dir")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(dir, "bsub")
	seen := filepath.Join(dir, "seen")
	body := "#!/bin/sh\n{ printf '%s\\n' \"$@\"; cat; } > \"$(dirname \"$0\")/seen\"\necho 'Job <42> is submitted'\n"
	if err := os.WriteFile(stub, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "job.lsf")
	if err := os.WriteFile(script, []byte("the script\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lsf := newTestLsfClient()
	lsf.bsubBin = stub
	id, err := lsf.Submit(t.Context(), script, []model.Dependency{{Type: model.DependencyAfterOK, JobIDs: []string{"1", "2"}}})
	if err != nil || id.String() != "42" {
		t.Fatalf("Submit = %q, %v", id, err)
	}
	got, err := os.ReadFile(seen)
	if err != nil {
		t.Fatal(err)
	}
	if want := "-w\ndone(1) && done(2)\n-ti\nthe script\n"; string(got) != want {
		t.Errorf("bsub got %q, want %q", got, want)
	}
}

func TestLsfSplitsItsDirectives(t *testing.T) {
	if got := directive.Split(`-n8 -gpu "num=1" -W10`, lsfAttached); !slices.Equal(got, []string{"-n 8", `-gpu "num=1"`, "-W 10"}) {
		t.Errorf("got %q", got)
	}
}

// num=N/task is GPUs for each rank, and is written back as that when the hosts are not known.
func TestGpusPerTaskAreRead(t *testing.T) {
	for value, want := range map[string]model.GpuSpec{
		"num=2/task": {Count: 2, Per: model.GpuPerRank},
		"num=2/host": {Count: 2, Per: model.GpuPerNode},
		"num=2":      {Count: 2, Per: model.GpuPerNode},
	} {
		if got := parseLsfGpuDirective(value); got.Count != want.Count || got.Per != want.Per {
			t.Errorf("%s: %d GPUs for %v, want %d for %v", value, got.Count, got.Per, want.Count, want.Per)
		}
	}
}
