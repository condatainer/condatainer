package scheduler

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func newTestPbsScheduler() *PbsScheduler {
	return &PbsScheduler{
		qsubBin:     "/usr/bin/qsub",
		directiveRe: regexp.MustCompile(`^\s*#PBS\s+(.+)$`),
		jobIDRe:     regexp.MustCompile(`^(\d+\..*|^\d+)$`),
	}
}

// Test that scheduler uses outputDir for log files
func TestPbsCreateScriptUsesOutputDir(t *testing.T) {
	tmpOutputDir := t.TempDir()

	pbs := newTestPbsScheduler()

	jobSpec := &JobSpec{
		Name:    "pbstest/job",
		Command: "echo 'hello'",
		Specs: &ScriptSpecs{
			RemainingFlags: []string{},
			Spec: &ResourceSpec{
				CpusPerTask: 1,
			},
		},
	}

	scriptPath, err := pbs.CreateScriptWithSpec(jobSpec, tmpOutputDir)
	if err != nil {
		t.Fatalf("CreateScriptWithSpec failed: %v", err)
	}

	// Ensure the generated script uses outputDir for logs
	logPath := filepath.Join(tmpOutputDir, "pbstest--job.log")
	content, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatalf("Failed to read generated script: %v", err)
	}
	if !strings.Contains(string(content), fmt.Sprintf("-o %s", logPath)) {
		t.Errorf("Generated script does not contain expected output path %s\nScript:\n%s", logPath, string(content))
	}
}

// PBS has no working directory directive, so the script changes into it and writes no -d.
func TestPbsScriptChangesToTheWorkDir(t *testing.T) {
	workDir := filepath.Join(t.TempDir(), "my dir")
	jobSpec := &JobSpec{
		Name:    "workdir",
		Command: "echo hi",
		Specs: &ScriptSpecs{
			Control: RuntimeConfig{WorkDir: workDir},
			Spec:    &ResourceSpec{CpusPerTask: 1},
		},
	}
	scriptPath, err := newTestPbsScheduler().CreateScriptWithSpec(jobSpec, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	content, _ := os.ReadFile(scriptPath)
	if strings.Contains(string(content), "#PBS -d") {
		t.Errorf("the script has a -d directive, which PBS Pro rejects\n%s", content)
	}
	if want := "cd '" + workDir + "' || exit 1\n"; !strings.Contains(string(content), want) {
		t.Errorf("the script does not contain %q\n%s", want, content)
	}
}

// One log for both streams is -j oe, and two streams of one path never get both -o and -e.
func TestPbsScriptMergesOneLog(t *testing.T) {
	for _, tc := range []struct {
		name           string
		stdout, stderr string
		wantMerge      bool
	}{
		{"one file", "job.log", "job.log", true},
		{"two files", "job.out", "job.err", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			jobSpec := &JobSpec{
				Name:    "merge",
				Command: "echo hi",
				Specs: &ScriptSpecs{
					Control: RuntimeConfig{WorkDir: t.TempDir(), Stdout: tc.stdout, Stderr: tc.stderr},
					Spec:    &ResourceSpec{CpusPerTask: 1},
				},
			}
			scriptPath, err := newTestPbsScheduler().CreateScriptWithSpec(jobSpec, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			content, _ := os.ReadFile(scriptPath)
			text := string(content)
			if got := strings.Contains(text, "#PBS -j oe"); got != tc.wantMerge {
				t.Errorf("-j oe present = %v, want %v\n%s", got, tc.wantMerge, text)
			}
			if tc.wantMerge && strings.Contains(text, "#PBS -e ") {
				t.Errorf("a merged log has an -e directive\n%s", text)
			}
			if !tc.wantMerge && !strings.Contains(text, "#PBS -e ") {
				t.Errorf("two logs have no -e directive\n%s", text)
			}
		})
	}
}

func TestPbsEmailParsing(t *testing.T) {
	tests := []struct {
		name         string
		scriptLines  []string
		wantBegin    bool
		wantEnd      bool
		wantFail     bool
		wantMailUser string
	}{
		{
			name: "all notifications (abe)",
			scriptLines: []string{
				"#!/bin/bash",
				"#PBS -m abe",
				"#PBS -M test@example.com",
			},
			wantBegin:    true,
			wantEnd:      true,
			wantFail:     true,
			wantMailUser: "test@example.com",
		},
		{
			name: "begin and end only (be)",
			scriptLines: []string{
				"#!/bin/bash",
				"#PBS -m be",
				"#PBS -M user@domain.org",
			},
			wantBegin:    true,
			wantEnd:      true,
			wantFail:     false,
			wantMailUser: "user@domain.org",
		},
		{
			name: "abort/fail only (a)",
			scriptLines: []string{
				"#!/bin/bash",
				"#PBS -m a",
			},
			wantBegin: false,
			wantEnd:   false,
			wantFail:  true,
		},
		{
			name: "end only (e)",
			scriptLines: []string{
				"#!/bin/bash",
				"#PBS -m e",
			},
			wantBegin: false,
			wantEnd:   true,
			wantFail:  false,
		},
		{
			name: "begin only (b)",
			scriptLines: []string{
				"#!/bin/bash",
				"#PBS -m b",
			},
			wantBegin: true,
			wantEnd:   false,
			wantFail:  false,
		},
		{
			name: "none disables all (n)",
			scriptLines: []string{
				"#!/bin/bash",
				"#PBS -m n",
			},
			wantBegin: false,
			wantEnd:   false,
			wantFail:  false,
		},
		{
			name: "no email directives",
			scriptLines: []string{
				"#!/bin/bash",
				"#PBS -N testjob",
			},
			wantBegin: false,
			wantEnd:   false,
			wantFail:  false,
		},
		{
			name: "mail user without mail options",
			scriptLines: []string{
				"#!/bin/bash",
				"#PBS -M admin@company.com",
			},
			wantBegin:    false,
			wantEnd:      false,
			wantFail:     false,
			wantMailUser: "admin@company.com",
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

			pbs := newTestPbsScheduler()
			specs, err := pbs.ReadScriptSpecs(scriptPath)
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

func TestPbsEmailScriptGeneration(t *testing.T) {
	tests := []struct {
		name         string
		emailOnBegin bool
		emailOnEnd   bool
		emailOnFail  bool
		mailUser     string
		wantMailOpts string // expected -m value (empty = not present)
		wantMailUser string // expected -M value (empty = not present)
	}{
		{
			name:         "all three notifications",
			emailOnBegin: true,
			emailOnEnd:   true,
			emailOnFail:  true,
			mailUser:     "test@example.com",
			wantMailOpts: "bea",
			wantMailUser: "test@example.com",
		},
		{
			name:         "begin and end only",
			emailOnBegin: true,
			emailOnEnd:   true,
			emailOnFail:  false,
			mailUser:     "user@domain.org",
			wantMailOpts: "be",
			wantMailUser: "user@domain.org",
		},
		{
			name:         "end only",
			emailOnBegin: false,
			emailOnEnd:   true,
			emailOnFail:  false,
			wantMailOpts: "e",
			wantMailUser: "",
		},
		{
			name:         "fail only",
			emailOnBegin: false,
			emailOnEnd:   false,
			emailOnFail:  true,
			mailUser:     "admin@company.com",
			wantMailOpts: "a",
			wantMailUser: "admin@company.com",
		},
		{
			name:         "no email notifications",
			emailOnBegin: false,
			emailOnEnd:   false,
			emailOnFail:  false,
			wantMailOpts: "",
			wantMailUser: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			pbs := newTestPbsScheduler()

			jobSpec := &JobSpec{
				Name:    "test_job",
				Command: "echo 'test'",
				Specs: &ScriptSpecs{
					Control: RuntimeConfig{
						JobName:      "test_job",
						EmailOnBegin: tt.emailOnBegin,
						EmailOnEnd:   tt.emailOnEnd,
						EmailOnFail:  tt.emailOnFail,
						MailUser:     tt.mailUser,
					},
					Spec: &ResourceSpec{
						CpusPerTask:  4,
						MemPerNodeMB: 8000,
						Time:         time.Hour,
					},
					RemainingFlags: []string{},
				},
			}

			scriptPath, err := pbs.CreateScriptWithSpec(jobSpec, tmpDir)
			if err != nil {
				t.Fatalf("Failed to create script: %v", err)
			}

			content, err := os.ReadFile(scriptPath)
			if err != nil {
				t.Fatalf("Failed to read generated script: %v", err)
			}
			scriptContent := string(content)

			// Check -m directive
			if tt.wantMailOpts != "" {
				expectedLine := "#PBS -m " + tt.wantMailOpts
				if !strings.Contains(scriptContent, expectedLine) {
					t.Errorf("Script missing expected line: %q\nScript content:\n%s", expectedLine, scriptContent)
				}
			} else {
				if strings.Contains(scriptContent, "#PBS -m ") {
					t.Errorf("Script should not contain -m directive\nScript content:\n%s", scriptContent)
				}
			}

			// Check -M directive
			if tt.wantMailUser != "" {
				expectedLine := "#PBS -M " + tt.wantMailUser
				if !strings.Contains(scriptContent, expectedLine) {
					t.Errorf("Script missing expected line: %q\nScript content:\n%s", expectedLine, scriptContent)
				}
			} else {
				if strings.Contains(scriptContent, "#PBS -M ") {
					t.Errorf("Script should not contain -M directive\nScript content:\n%s", scriptContent)
				}
			}
		})
	}
}

func TestPbsEmailRoundTrip(t *testing.T) {
	tmpDir := t.TempDir()

	originalScript := `#!/bin/bash
#PBS -N email_test
#PBS -l select=1:ncpus=8:mem=16gb
#PBS -l walltime=02:00:00
#PBS -m abe
#PBS -M roundtrip@example.com

echo "Running job"
`
	scriptPath := filepath.Join(tmpDir, "original.sh")
	if err := os.WriteFile(scriptPath, []byte(originalScript), 0644); err != nil {
		t.Fatalf("Failed to create test script: %v", err)
	}

	pbs := newTestPbsScheduler()

	// Parse the original script
	specs, err := pbs.ReadScriptSpecs(scriptPath)
	if err != nil {
		t.Fatalf("Failed to parse script: %v", err)
	}

	// Verify parsing
	if !specs.Control.EmailOnBegin || !specs.Control.EmailOnEnd || !specs.Control.EmailOnFail {
		t.Errorf("Parsing failed: EmailOnBegin=%v, EmailOnEnd=%v, EmailOnFail=%v",
			specs.Control.EmailOnBegin, specs.Control.EmailOnEnd, specs.Control.EmailOnFail)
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
	if specs.Spec.CpusPerTask != 8 {
		t.Errorf("CpusPerTask = %d; want 8", specs.Spec.CpusPerTask)
	}
	if specs.Spec.MemPerNodeMB != 16*1024 {
		t.Errorf("MemPerNodeMB = %d; want %d", specs.Spec.MemPerNodeMB, 16*1024)
	}

	// Generate a new script from the parsed specs
	jobSpec := &JobSpec{
		Name:    "email_test",
		Command: "echo 'Running job'",
		Specs:   specs,
	}

	newScriptPath, err := pbs.CreateScriptWithSpec(jobSpec, tmpDir)
	if err != nil {
		t.Fatalf("Failed to create script: %v", err)
	}

	content, err := os.ReadFile(newScriptPath)
	if err != nil {
		t.Fatalf("Failed to read generated script: %v", err)
	}
	scriptContent := string(content)

	// Verify the generated script contains the email directives
	if !strings.Contains(scriptContent, "#PBS -m bea") {
		t.Errorf("Generated script missing -m directive:\n%s", scriptContent)
	}
	if !strings.Contains(scriptContent, "#PBS -M roundtrip@example.com") {
		t.Errorf("Generated script missing -M directive:\n%s", scriptContent)
	}

	// Verify NO duplicates
	mailOptsCount := strings.Count(scriptContent, "#PBS -m ")
	mailUserCount := strings.Count(scriptContent, "#PBS -M ")
	if mailOptsCount != 1 {
		t.Errorf("Expected exactly 1 -m directive, found %d:\n%s", mailOptsCount, scriptContent)
	}
	if mailUserCount != 1 {
		t.Errorf("Expected exactly 1 -M directive, found %d:\n%s", mailUserCount, scriptContent)
	}
}

func TestPbsResourceParsing(t *testing.T) {
	tests := []struct {
		name            string
		lines           []string
		wantCpusPerTask int
		wantMemMB       int64
		wantTime        time.Duration
		wantGpu         *GpuSpec
		wantUnparsed    bool
	}{
		{
			name: "select format with ncpus, mem",
			lines: []string{
				"#!/bin/bash",
				"#PBS -l select=1:ncpus=4:mem=8gb",
			},
			wantCpusPerTask: 4,
			wantMemMB:       8 * 1024,
		},
		{
			name: "walltime only",
			lines: []string{
				"#!/bin/bash",
				"#PBS -l walltime=02:30:00",
			},
			wantCpusPerTask: 1, // default
			wantTime:        2*time.Hour + 30*time.Minute,
		},
		{
			name: "nodes/ppn format",
			lines: []string{
				"#!/bin/bash",
				"#PBS -l nodes=1:ppn=8",
			},
			wantUnparsed: true,
		},
		{
			name: "ngpus resource",
			lines: []string{
				"#!/bin/bash",
				"#PBS -l select=1:ncpus=4:mem=16gb:ngpus=2",
			},
			wantCpusPerTask: 4,
			wantMemMB:       16 * 1024,
			wantGpu:         &GpuSpec{Type: "gpu", Count: 2, Raw: "ngpus=2"},
		},
		{
			// #PBS -l gpus=... is old Torque syntax; PBS Pro requires ngpus= inside select=.
			name: "gpus standalone -l is old Torque syntax: unparsed",
			lines: []string{
				"#!/bin/bash",
				"#PBS -l select=1:ncpus=4",
				"#PBS -l gpus=a100:2",
			},
			wantUnparsed: true,
		},
		{
			name: "multiple resource lines",
			lines: []string{
				"#!/bin/bash",
				"#PBS -l select=1:ncpus=16:mem=32gb",
				"#PBS -l walltime=04:00:00",
			},
			wantCpusPerTask: 16,
			wantMemMB:       32 * 1024,
			wantTime:        4 * time.Hour,
		},
		{
			name: "select with all resources",
			lines: []string{
				"#!/bin/bash",
				"#PBS -N fulltest",
				"#PBS -l select=1:ncpus=8:mem=64gb:ngpus=4",
				"#PBS -l walltime=12:00:00",
				"#PBS -m abe",
				"#PBS -M user@example.com",
			},
			wantCpusPerTask: 8,
			wantMemMB:       64 * 1024,
			wantTime:        12 * time.Hour,
			wantGpu:         &GpuSpec{Type: "gpu", Count: 4, Raw: "ngpus=4"},
		},
		{
			name: "memory in mb",
			lines: []string{
				"#!/bin/bash",
				"#PBS -l select=1:ncpus=2:mem=4096mb",
			},
			wantCpusPerTask: 2,
			wantMemMB:       4096,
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

			pbs := newTestPbsScheduler()
			specs, err := pbs.ReadScriptSpecs(scriptPath)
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

			if specs.Spec.CpusPerTask != tt.wantCpusPerTask {
				t.Errorf("CpusPerTask = %d; want %d", specs.Spec.CpusPerTask, tt.wantCpusPerTask)
			}
			if tt.wantMemMB > 0 && specs.Spec.MemPerNodeMB != tt.wantMemMB {
				t.Errorf("MemPerNodeMB = %d; want %d", specs.Spec.MemPerNodeMB, tt.wantMemMB)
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

func TestPbsMemoryParsing(t *testing.T) {
	t.Run("parsePbsMemory (returns KB)", func(t *testing.T) {
		tests := []struct {
			input  string
			wantKB int64
		}{
			{"8gb", 8 * 1024 * 1024},
			{"1024mb", 1024 * 1024},
			{"4096kb", 4096},
			{"1tb", 1024 * 1024 * 1024},
			{"1048576b", 1024},
		}

		for _, tt := range tests {
			kb, err := parsePbsMemory(tt.input)
			if err != nil {
				t.Errorf("parsePbsMemory(%q) error: %v", tt.input, err)
				continue
			}
			if kb != tt.wantKB {
				t.Errorf("parsePbsMemory(%q) = %d KB; want %d KB", tt.input, kb, tt.wantKB)
			}
		}
	})

}

func TestPbsIsAvailable(t *testing.T) {
	t.Run("with binary", func(t *testing.T) {
		pbs := newTestPbsScheduler()
		if !pbs.IsAvailable() {
			t.Error("Expected IsAvailable to return true when binary is set")
		}
	})

	t.Run("no binary", func(t *testing.T) {
		pbs := &PbsScheduler{}
		if pbs.IsAvailable() {
			t.Error("Expected IsAvailable to return false when no binary is set")
		}
	})
}

func TestPbsIsInsideJob(t *testing.T) {
	t.Run("inside job", func(t *testing.T) {
		clearJobEnvVars(t)
		t.Setenv("PBS_JOBID", "67890.pbs-server")
		pbs := newTestPbsScheduler()
		if !pbs.IsInsideJob() {
			t.Error("Expected IsInsideJob to return true when PBS_JOBID is set")
		}
	})

	t.Run("not in job", func(t *testing.T) {
		clearJobEnvVars(t)
		pbs := newTestPbsScheduler()
		if pbs.IsInsideJob() {
			t.Error("Expected IsInsideJob to return false when PBS_JOBID is not set")
		}
	})
}

func TestPbsGetInfo(t *testing.T) {
	clearJobEnvVars(t)
	pbs := newTestPbsScheduler()

	if pbs.GetType() != SchedulerPBS {
		t.Errorf("GetType() = %q; want %q", pbs.GetType(), SchedulerPBS)
	}
	if pbs.GetBinary() != "/usr/bin/qsub" {
		t.Errorf("GetBinary() = %q; want %q", pbs.GetBinary(), "/usr/bin/qsub")
	}
	if pbs.IsInsideJob() {
		t.Error("IsInsideJob() should be false")
	}
	if !pbs.IsAvailable() {
		t.Error("IsAvailable() should be true")
	}
}

func TestPbsReadsAScript(t *testing.T) {
	tmpDir := t.TempDir()

	script := `#!/bin/bash
#PBS -N testjob
#PBS -l select=1:ncpus=4:mem=8gb:ngpus=1
#PBS -l walltime=02:00:00
#PBS -m e
#PBS -M user@example.com

echo "Running job"
`
	scriptPath := filepath.Join(tmpDir, "test.sh")
	if err := os.WriteFile(scriptPath, []byte(script), 0644); err != nil {
		t.Fatalf("Failed to create test script: %v", err)
	}

	specs, err := newPbsParser().ReadScriptSpecs(scriptPath)
	if err != nil {
		t.Fatalf("ReadScriptSpecs failed: %v", err)
	}

	if specs.Spec == nil {
		t.Fatal("Spec is nil; want non-nil")
	}
	if specs.Spec.CpusPerTask != 4 {
		t.Errorf("CpusPerTask = %d; want 4", specs.Spec.CpusPerTask)
	}
	if specs.Spec.MemPerNodeMB != 8*1024 {
		t.Errorf("MemPerNodeMB = %d; want %d", specs.Spec.MemPerNodeMB, 8*1024)
	}
	if specs.Spec.Gpu == nil || specs.Spec.Gpu.Count != 1 {
		t.Errorf("Gpu = %+v; want count 1", specs.Spec.Gpu)
	}
	if specs.Spec.Time != 2*time.Hour {
		t.Errorf("Time = %v; want 2h", specs.Spec.Time)
	}
	if !specs.Control.EmailOnEnd {
		t.Error("EmailOnEnd should be true")
	}
	if specs.Control.MailUser != "user@example.com" {
		t.Errorf("MailUser = %q; want %q", specs.Control.MailUser, "user@example.com")
	}
	// RemainingFlags should be empty - all flags above are recognized and parsed into typed fields
	if len(specs.RemainingFlags) != 0 {
		t.Errorf("RemainingFlags count = %d; want 0 (all flags were recognized)", len(specs.RemainingFlags))
	}
}

func TestPbsNodeTaskParsing(t *testing.T) {
	tests := []struct {
		name             string
		lines            []string
		wantNodes        int
		wantTasksPerNode int
		wantCpusPerTask  int
		wantUnparsed     bool
	}{
		{
			name: "select with mpiprocs",
			lines: []string{
				"#!/bin/bash",
				"#PBS -l select=4:ncpus=8:mpiprocs=2:mem=8gb",
			},
			wantNodes:        4,
			wantTasksPerNode: 2,
			wantCpusPerTask:  4, // ncpus(8) / mpiprocs(2) = 4 threads per task
		},
		{
			name: "select without mpiprocs",
			lines: []string{
				"#!/bin/bash",
				"#PBS -l select=2:ncpus=4",
			},
			wantNodes:        2,
			wantTasksPerNode: 1, // default, no mpiprocs
			wantCpusPerTask:  4,
		},
		{
			name: "nodes format",
			lines: []string{
				"#!/bin/bash",
				"#PBS -l nodes=3:ppn=8",
			},
			wantUnparsed: true,
		},
		{
			name: "select=1 single node",
			lines: []string{
				"#!/bin/bash",
				"#PBS -l select=1:ncpus=4:mem=16gb",
			},
			wantNodes:        1,
			wantTasksPerNode: 1,
			wantCpusPerTask:  4,
		},
		{
			name: "defaults no resource directives",
			lines: []string{
				"#!/bin/bash",
				"#PBS -N testjob",
			},
			wantNodes:        1,
			wantTasksPerNode: 0,
			wantCpusPerTask:  1, // default
		},
		{
			name: "select with mpiprocs and ngpus",
			lines: []string{
				"#!/bin/bash",
				"#PBS -l select=2:ncpus=16:mpiprocs=4:mem=32gb:ngpus=1",
			},
			wantNodes:        2,
			wantTasksPerNode: 4,
			wantCpusPerTask:  4, // ncpus(16) / mpiprocs(4) = 4 threads per task
		},
		{
			name: "ncpus not divisible by mpiprocs: unparsed",
			lines: []string{
				"#!/bin/bash",
				"#PBS -l select=4:ncpus=7:mpiprocs=2:mem=8gb",
			},
			wantUnparsed: true, // 7 % 2 != 0 → unparsed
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

			pbs := newTestPbsScheduler()
			specs, err := pbs.ReadScriptSpecs(scriptPath)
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

			if specs.Spec.Nodes != tt.wantNodes {
				t.Errorf("Nodes = %d; want %d", specs.Spec.Nodes, tt.wantNodes)
			}
			if specs.Spec.TasksPerNode != tt.wantTasksPerNode {
				t.Errorf("TasksPerNode = %d; want %d", specs.Spec.TasksPerNode, tt.wantTasksPerNode)
			}
			if specs.Spec.CpusPerTask != tt.wantCpusPerTask {
				t.Errorf("CpusPerTask = %d; want %d", specs.Spec.CpusPerTask, tt.wantCpusPerTask)
			}
		})
	}
}

func TestPbsMultiChunkParsing(t *testing.T) {
	tests := []struct {
		name             string
		lines            []string
		wantCpusPerTask  int
		wantMemPerCpuMB  int64
		wantNodes        int
		wantNtasks       int
		wantTasksPerNode int // Ceiling division for cross-scheduler translation
		wantUnparsed     bool
	}{
		{
			name: "uniform mpiprocs uniform mem",
			lines: []string{
				"#!/bin/bash",
				"#PBS -l select=2:ncpus=8:mpiprocs=2:mem=16gb+2:ncpus=8:mpiprocs=2:mem=16gb",
			},
			// CpusPerTask: 8/2=4; MemPerCpuMB: 16*1024/8=2048; Nodes: 2+2=4; Ntasks: 4+4=8
			// TasksPerNode: (8+4-1)/4 = 2 (ceiling = exact for uniform)
			wantCpusPerTask:  4,
			wantMemPerCpuMB:  2048,
			wantNodes:        4,
			wantNtasks:       8,
			wantTasksPerNode: 2,
		},
		{
			name: "uniform mpiprocs no mem",
			lines: []string{
				"#!/bin/bash",
				"#PBS -l select=2:ncpus=8:mpiprocs=2+2:ncpus=8:mpiprocs=2",
			},
			// TasksPerNode: (8+4-1)/4 = 2
			wantCpusPerTask:  4,
			wantNodes:        4,
			wantNtasks:       8,
			wantTasksPerNode: 2,
		},
		{
			name: "non-uniform mpiprocs same CpusPerTask no mem",
			lines: []string{
				"#!/bin/bash",
				"#PBS -l select=2:ncpus=4:mpiprocs=2+1:ncpus=8:mpiprocs=4",
			},
			// CpusPerTask: 4/2=2 and 8/4=2 (uniform); Nodes: 2+1=3; Ntasks: 4+4=8
			// TasksPerNode: (8+3-1)/3 = 3 (ceiling, non-uniform)
			wantCpusPerTask:  2,
			wantNodes:        3,
			wantNtasks:       8,
			wantTasksPerNode: 3,
		},
		{
			name: "non-uniform mem per cpu: unparsed",
			lines: []string{
				"#!/bin/bash",
				"#PBS -l select=2:ncpus=8:mpiprocs=2:mem=16gb+2:ncpus=8:mpiprocs=2:mem=32gb",
			},
			// MemPerCpu: 16*1024/8=2048 vs 32*1024/8=4096 → non-uniform → unparsed
			wantUnparsed: true,
		},
		{
			name: "non-uniform CpusPerTask: unparsed",
			lines: []string{
				"#!/bin/bash",
				"#PBS -l select=1:ncpus=8:mpiprocs=2+1:ncpus=2:mpiprocs=1",
			},
			// CpusPerTask: 8/2=4 vs 2/1=2 (non-uniform) → unparsed
			wantUnparsed: true,
		},
		{
			name: "GPU in multi-chunk: unparsed",
			lines: []string{
				"#!/bin/bash",
				"#PBS -l select=1:ncpus=4:ngpus=2+1:ncpus=4:ngpus=2",
			},
			// ngpus= inside multi-chunk select is not supported → unparsed
			wantUnparsed: true,
		},
		{
			name: "three-chunk uniform",
			lines: []string{
				"#!/bin/bash",
				"#PBS -l select=1:ncpus=8:mpiprocs=2+2:ncpus=8:mpiprocs=2+1:ncpus=8:mpiprocs=2",
			},
			// Nodes: 1+2+1=4; Ntasks: 2+4+2=8
			// TasksPerNode: (8+4-1)/4 = 2 (ceiling = exact for uniform)
			wantCpusPerTask:  4,
			wantNodes:        4,
			wantNtasks:       8,
			wantTasksPerNode: 2,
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

			pbs := newTestPbsScheduler()
			specs, err := pbs.ReadScriptSpecs(scriptPath)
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

			if specs.Spec.CpusPerTask != tt.wantCpusPerTask {
				t.Errorf("CpusPerTask = %d; want %d", specs.Spec.CpusPerTask, tt.wantCpusPerTask)
			}
			if specs.Spec.MemPerCpuMB != tt.wantMemPerCpuMB {
				t.Errorf("MemPerCpuMB = %d; want %d", specs.Spec.MemPerCpuMB, tt.wantMemPerCpuMB)
			}
			if specs.Spec.Nodes != tt.wantNodes {
				t.Errorf("Nodes = %d; want %d", specs.Spec.Nodes, tt.wantNodes)
			}
			if specs.Spec.Ntasks != tt.wantNtasks {
				t.Errorf("Ntasks = %d; want %d", specs.Spec.Ntasks, tt.wantNtasks)
			}
			if specs.Spec.TasksPerNode != tt.wantTasksPerNode {
				t.Errorf("TasksPerNode = %d; want %d (ceiling for cross-scheduler translation)", specs.Spec.TasksPerNode, tt.wantTasksPerNode)
			}
		})
	}
}

func TestParsePbsWalltime(t *testing.T) {
	tests := []struct {
		in      string
		want    time.Duration
		wantErr bool
	}{
		{in: "90", want: 90 * time.Second},
		{in: "1:30", want: 90 * time.Second},
		{in: "1:00:30", want: time.Hour + 30*time.Second},
		{in: "01:30:00", want: 90 * time.Minute},
		{in: "100:00:00", want: 100 * time.Hour},
		{in: "0:90", want: 90 * time.Second},
		{in: "00:00:00", want: 0},
		{in: " 2:00:00 ", want: 2 * time.Hour},
		{in: "0:0:90.5", want: 90 * time.Second},
		{in: "", wantErr: true},
		{in: "abc", wantErr: true},
		{in: "-5", wantErr: true},
		{in: "1::2", wantErr: true},
		{in: "1:2:3:4", wantErr: true},
		{in: "10.", wantErr: true},
	}
	for _, tt := range tests {
		got, err := parsePbsWalltime(tt.in)
		if (err != nil) != tt.wantErr {
			t.Errorf("parsePbsWalltime(%q) error = %v; wantErr %v", tt.in, err, tt.wantErr)
			continue
		}
		if err == nil && got != tt.want {
			t.Errorf("parsePbsWalltime(%q) = %v; want %v", tt.in, got, tt.want)
		}
	}
}

// A script's walltime is read as PBS reads it: the last field is seconds.
func TestPbsScriptWalltime(t *testing.T) {
	for _, tt := range []struct {
		value string
		want  time.Duration
	}{
		{"90", 90 * time.Second},
		{"1:30", 90 * time.Second},
		{"01:30:00", 90 * time.Minute},
	} {
		scriptPath := filepath.Join(t.TempDir(), "job.sh")
		body := "#!/bin/bash\n#PBS -l select=1:ncpus=1\n#PBS -l walltime=" + tt.value + "\n"
		if err := os.WriteFile(scriptPath, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		specs, err := newTestPbsScheduler().ReadScriptSpecs(scriptPath)
		if err != nil {
			t.Fatalf("walltime=%s: %v", tt.value, err)
		}
		if specs.Spec == nil || specs.Spec.Time != tt.want {
			t.Errorf("walltime=%s: Time = %+v; want %v", tt.value, specs.Spec, tt.want)
		}
	}
}

func TestPbsGetJobResources(t *testing.T) {
	sched := &PbsScheduler{}

	t.Run("not in job", func(t *testing.T) {
		clearJobEnvVars(t)
		if res := sched.GetJobResources(); res != nil {
			t.Fatalf("expected nil, got %+v", res)
		}
	})

	t.Run("cpus and gpus", func(t *testing.T) {
		clearJobEnvVars(t)
		t.Setenv("PBS_JOBID", "67890.pbs-server")
		t.Setenv("NCPUS", "8")
		t.Setenv("CUDA_VISIBLE_DEVICES", "0,1,2")

		res := sched.GetJobResources()
		if res == nil {
			t.Fatal("expected non-nil")
		}
		if res.CpusPerTask != 8 {
			t.Errorf("CpusPerTask = %d; want 8", res.CpusPerTask)
		}
		if res.Gpu == nil || res.Gpu.Count != 3 {
			t.Errorf("Gpu.Count = %v; want 3", res.Gpu)
		}
	})

	t.Run("nodes and tasks", func(t *testing.T) {
		clearJobEnvVars(t)
		t.Setenv("PBS_JOBID", "67890.pbs-server")
		t.Setenv("NCPUS", "2") // cpus per task (ompthreads per chunk)
		t.Setenv("PBS_NODEFILE", nodeFile(t, "a", "a", "b", "b", "b"))

		res := sched.GetJobResources()
		if res == nil {
			t.Fatal("expected non-nil")
		}
		if res.Nodes != 2 {
			t.Errorf("Nodes = %d; want 2", res.Nodes)
		}
		if res.Ntasks != 5 {
			t.Errorf("Ntasks = %d; want 5, one per node file line", res.Ntasks)
		}
		if res.CpusPerTask != 2 {
			t.Errorf("CpusPerTask = %d; want 2", res.CpusPerTask)
		}
	})

	t.Run("NCPUS direct", func(t *testing.T) {
		clearJobEnvVars(t)
		t.Setenv("PBS_JOBID", "67890")
		t.Setenv("NCPUS", "12")

		res := sched.GetJobResources()
		if res == nil {
			t.Fatal("expected non-nil")
		}
		if res.CpusPerTask != 12 {
			t.Errorf("CpusPerTask = %d; want 12", res.CpusPerTask)
		}
	})

	t.Run("partial data", func(t *testing.T) {
		clearJobEnvVars(t)
		t.Setenv("PBS_JOBID", "67890")
		t.Setenv("NCPUS", "4")

		res := sched.GetJobResources()
		if res == nil {
			t.Fatal("expected non-nil")
		}
		if res.CpusPerTask != 4 {
			t.Errorf("CpusPerTask = %d; want 4", res.CpusPerTask)
		}
		if res.MemPerNodeMB != 0 {
			t.Errorf("MemPerNodeMB should be 0 (not set), got %d", res.MemPerNodeMB)
		}
		if res.Gpu != nil {
			t.Errorf("Gpu should be nil, got %+v", res.Gpu)
		}
	})

	t.Run("invalid values", func(t *testing.T) {
		clearJobEnvVars(t)
		t.Setenv("PBS_JOBID", "67890")
		t.Setenv("NCPUS", "not-a-number")
		t.Setenv("PBS_VMEM", "-100")

		res := sched.GetJobResources()
		if res == nil {
			t.Fatal("expected non-nil")
		}
		if res.CpusPerTask != 0 {
			t.Errorf("CpusPerTask should be 0 for invalid value, got %d", res.CpusPerTask)
		}
		if res.MemPerNodeMB != 0 {
			t.Errorf("MemPerNodeMB should be 0 for negative value, got %d", res.MemPerNodeMB)
		}
	})
}

// TestPbsOldStyleResourceUnparsed verifies that Torque-era standalone -l
// resource directives (ncpus=, mem=, ngpus=, gpus=) are rejected and trigger
// left unparsed (Spec == nil), consistent with how nodes= is handled.
func TestPbsOldStyleResourceUnparsed(t *testing.T) {
	tests := []struct {
		name  string
		lines []string
	}{
		{
			name: "standalone ncpus",
			lines: []string{
				"#!/bin/bash",
				"#PBS -l ncpus=8",
			},
		},
		{
			name: "standalone mem",
			lines: []string{
				"#!/bin/bash",
				"#PBS -l mem=16gb",
			},
		},
		{
			name: "standalone ngpus",
			lines: []string{
				"#!/bin/bash",
				"#PBS -l ngpus=2",
			},
		},
		{
			name: "standalone gpus",
			lines: []string{
				"#!/bin/bash",
				"#PBS -l gpus=2",
			},
		},
		{
			name: "mixed: valid select then old-style mem",
			lines: []string{
				"#!/bin/bash",
				"#PBS -l select=1:ncpus=4",
				"#PBS -l mem=8gb",
			},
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

			pbs := newTestPbsScheduler()
			specs, err := pbs.ReadScriptSpecs(scriptPath)
			if err != nil {
				t.Fatalf("ReadScriptSpecs failed: %v", err)
			}
			if specs.Spec != nil {
				t.Errorf("Spec = %+v; want nil (expected unparsed for old Torque syntax)", specs.Spec)
			}
		})
	}
}

// TestPbsNonUniformMpiScriptGen tests CreateScriptWithSpec for non-uniform MPI distributions
// where Ntasks % Nodes != 0. The scheduler should emit two select= chunks.
func TestPbsNonUniformMpiScriptGen(t *testing.T) {
	tests := []struct {
		name       string
		spec       *ResourceSpec
		wantSelect string // expected substring in #PBS -l line
		wantErr    bool
	}{
		{
			name: "non-uniform with MemPerNodeMB: two chunks same mem",
			spec: &ResourceSpec{
				Nodes:        4,
				Ntasks:       14,
				CpusPerTask:  2,
				MemPerNodeMB: 16384,
			},
			// ceil(14/4)=4 → 3 full nodes and one with 2 ranks
			wantSelect: "select=3:ncpus=8:mpiprocs=4:ompthreads=2:mem=16384mb+1:ncpus=4:mpiprocs=2:ompthreads=2:mem=16384mb",
		},
		{
			name: "non-uniform with MemPerCpuMB: derived mem differs per chunk",
			spec: &ResourceSpec{
				Nodes:       4,
				Ntasks:      14,
				CpusPerTask: 2,
				MemPerCpuMB: 2048,
			},
			// full chunk: mem=2048*8=16384mb; remainder: mem=2048*4=8192mb
			wantSelect: "select=3:ncpus=8:mpiprocs=4:ompthreads=2:mem=16384mb+1:ncpus=4:mpiprocs=2:ompthreads=2:mem=8192mb",
		},
		{
			name: "non-uniform no mem: two chunks without mem",
			spec: &ResourceSpec{
				Nodes:       4,
				Ntasks:      14,
				CpusPerTask: 2,
			},
			wantSelect: "select=3:ncpus=8:mpiprocs=4:ompthreads=2+1:ncpus=4:mpiprocs=2:ompthreads=2",
		},
		{
			name: "the ranks of the remainder nodes add up: 9 ranks over 6 nodes",
			spec: &ResourceSpec{
				Nodes:       6,
				Ntasks:      9,
				CpusPerTask: 2,
			},
			// 3 nodes of 2 ranks, then 3 nodes of 1 rank
			wantSelect: "select=3:ncpus=4:mpiprocs=2:ompthreads=2+3:ncpus=2",
		},
		{
			name: "no node is left empty: 4 ranks over 3 nodes",
			spec: &ResourceSpec{
				Nodes:       3,
				Ntasks:      4,
				CpusPerTask: 1,
			},
			wantSelect: "select=1:ncpus=2:mpiprocs=2:ompthreads=1+2:ncpus=1",
		},
		{
			name: "fewer ranks than nodes: only the nodes with a rank",
			spec: &ResourceSpec{
				Nodes:       4,
				Ntasks:      3,
				CpusPerTask: 1,
			},
			wantSelect: "select=3:ncpus=1",
		},
		{
			name: "uniform Ntasks divisible by Nodes: single chunk (inferred tasksPerNode)",
			spec: &ResourceSpec{
				Nodes:        4,
				Ntasks:       12,
				CpusPerTask:  2,
				MemPerNodeMB: 8192,
			},
			// 12%4==0 → tasksPerNode=3 inferred
			// single chunk: select=4:ncpus=6:mpiprocs=3:ompthreads=2:mem=8192mb
			wantSelect: "select=4:ncpus=6:mpiprocs=3:ompthreads=2:mem=8192mb",
		},
		{
			name: "GPU with non-uniform Ntasks: error",
			spec: &ResourceSpec{
				Nodes:       4,
				Ntasks:      14,
				CpusPerTask: 2,
				Gpu:         &GpuSpec{Type: "gpu", Count: 1},
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			pbs := newTestPbsScheduler()

			jobSpec := &JobSpec{
				Name:    "mpi_job",
				Command: "mpirun ./app",
				Specs: &ScriptSpecs{
					Spec:           tt.spec,
					RemainingFlags: []string{},
				},
				Metadata: map[string]string{},
			}

			scriptPath, err := pbs.CreateScriptWithSpec(jobSpec, tmpDir)
			if tt.wantErr {
				if err == nil {
					t.Errorf("CreateScriptWithSpec succeeded; want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("CreateScriptWithSpec failed: %v", err)
			}

			content, err := os.ReadFile(scriptPath)
			if err != nil {
				t.Fatalf("Failed to read generated script: %v", err)
			}
			scriptContent := string(content)

			if !strings.Contains(scriptContent, tt.wantSelect) {
				t.Errorf("Script missing expected select directive:\n  want: %q\n  script:\n%s", tt.wantSelect, scriptContent)
			}
		})
	}
}

// Ranks with no node count are one chunk per rank, with the memory of one rank and no place of their own.
func TestPbsRanksWithoutNodes(t *testing.T) {
	for _, tc := range []struct {
		name string
		rs   ResourceSpec
		want string
		err  bool
	}{
		{"memory of the node figure", ResourceSpec{Ntasks: 4, CpusPerTask: 1, MemPerNodeMB: 2048}, "#PBS -l select=4:ncpus=1:mem=2048mb\n", false},
		{"memory per CPU", ResourceSpec{Ntasks: 4, CpusPerTask: 2, MemPerCpuMB: 1024}, "#PBS -l select=4:ncpus=2:mem=2048mb\n", false},
		{"exclusive", ResourceSpec{Ntasks: 2, CpusPerTask: 1, Exclusive: true}, "#PBS -l select=2:ncpus=1\n#PBS -l place=excl\n", false},
		{"GPU", ResourceSpec{Ntasks: 4, CpusPerTask: 1, Gpu: &GpuSpec{Type: "gpu", Count: 1}}, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rs := tc.rs
			jobSpec := &JobSpec{Name: "free", Command: "mpirun ./app", Specs: &ScriptSpecs{Spec: &rs, RemainingFlags: []string{}}, Metadata: map[string]string{}}
			scriptPath, err := newTestPbsScheduler().CreateScriptWithSpec(jobSpec, t.TempDir())
			if tc.err {
				if err == nil {
					t.Error("expected an error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			content, _ := os.ReadFile(scriptPath)
			if !strings.Contains(string(content), tc.want) {
				t.Errorf("script lacks %q\n%s", tc.want, content)
			}
			if !tc.rs.Exclusive && strings.Contains(string(content), "place=") {
				t.Errorf("a place line the site's default should decide\n%s", content)
			}
		})
	}
}

// Memory across the chunks of a select is read as the same per CPU, else the same per node, else unparsed.
func TestPbsMultiChunkMemory(t *testing.T) {
	tests := []struct {
		name            string
		selectBody      string
		wantUnparsed    bool
		wantNodes       int
		wantCpusPerTask int
		wantPerCpuMB    int64
		wantPerNodeMB   int64
	}{
		{name: "same per node, different per CPU", selectBody: "3:ncpus=8:mpiprocs=4:mem=16384mb+1:ncpus=4:mpiprocs=2:mem=16384mb", wantNodes: 4, wantCpusPerTask: 2, wantPerNodeMB: 16384},
		{name: "same per CPU, different per node", selectBody: "3:ncpus=8:mpiprocs=4:mem=16384mb+1:ncpus=4:mpiprocs=2:mem=8192mb", wantNodes: 4, wantCpusPerTask: 2, wantPerCpuMB: 2048},
		{name: "identical chunks", selectBody: "2:ncpus=8:mpiprocs=2:mem=16gb+2:ncpus=8:mpiprocs=2:mem=16gb", wantNodes: 4, wantCpusPerTask: 4, wantPerCpuMB: 2048},
		{name: "no memory", selectBody: "3:ncpus=8:mpiprocs=4+1:ncpus=4:mpiprocs=2", wantNodes: 4, wantCpusPerTask: 2},
		{name: "different both ways", selectBody: "2:ncpus=8:mpiprocs=2:mem=16gb+2:ncpus=8:mpiprocs=2:mem=32gb", wantUnparsed: true},
		{name: "memory in one chunk only", selectBody: "3:ncpus=8:mpiprocs=4:mem=16384mb+1:ncpus=4:mpiprocs=2", wantUnparsed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scriptPath := filepath.Join(t.TempDir(), "job.sh")
			body := "#!/bin/bash\n#PBS -l select=" + tt.selectBody + "\n"
			if err := os.WriteFile(scriptPath, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			specs, err := newTestPbsScheduler().ReadScriptSpecs(scriptPath)
			if err != nil {
				t.Fatal(err)
			}
			if tt.wantUnparsed {
				if specs.Spec != nil {
					t.Fatalf("Spec = %+v; want unparsed", specs.Spec)
				}
				return
			}
			got := specs.Spec
			if got == nil {
				t.Fatal("unparsed; want a parsed spec")
			}
			if got.Nodes != tt.wantNodes || got.CpusPerTask != tt.wantCpusPerTask ||
				got.MemPerCpuMB != tt.wantPerCpuMB || got.MemPerNodeMB != tt.wantPerNodeMB {
				t.Errorf("Nodes = %d, CpusPerTask = %d, MemPerCpuMB = %d, MemPerNodeMB = %d; want %d, %d, %d, %d",
					got.Nodes, got.CpusPerTask, got.MemPerCpuMB, got.MemPerNodeMB,
					tt.wantNodes, tt.wantCpusPerTask, tt.wantPerCpuMB, tt.wantPerNodeMB)
			}
		})
	}
}

// Every select the writer produces for an uneven layout reads back to the same spec.
func TestPbsUnevenSelectRoundTrip(t *testing.T) {
	for _, mem := range []struct {
		name string
		rs   ResourceSpec
	}{
		{"per node", ResourceSpec{MemPerNodeMB: 16384}},
		{"per CPU", ResourceSpec{MemPerCpuMB: 2048}},
		{"no memory", ResourceSpec{}},
	} {
		t.Run(mem.name, func(t *testing.T) {
			rs := mem.rs
			rs.Nodes, rs.Ntasks, rs.CpusPerTask = 4, 14, 2
			jobSpec := &JobSpec{
				Name:     "uneven",
				Command:  "mpirun ./app",
				Specs:    &ScriptSpecs{Spec: &rs, RemainingFlags: []string{}},
				Metadata: map[string]string{},
			}
			pbs := newTestPbsScheduler()
			scriptPath, err := pbs.CreateScriptWithSpec(jobSpec, t.TempDir())
			if err != nil {
				t.Fatalf("CreateScriptWithSpec: %v", err)
			}
			specs, err := pbs.ReadScriptSpecs(scriptPath)
			if err != nil {
				t.Fatal(err)
			}
			got := specs.Spec
			if got == nil {
				t.Fatal("the generated select does not parse")
			}
			if got.Nodes != rs.Nodes || got.Ntasks != rs.Ntasks || got.CpusPerTask != rs.CpusPerTask ||
				got.MemPerCpuMB != rs.MemPerCpuMB || got.MemPerNodeMB != rs.MemPerNodeMB {
				t.Errorf("read back %+v; wrote %+v", got, rs)
			}
		})
	}
}

// ompthreads is read when it equals the CPUs per rank, else the script is unparsed. The writer emits it for every chunk with more than one rank.
func TestPbsOmpThreads(t *testing.T) {
	tests := []struct {
		name         string
		selectBody   string
		wantUnparsed bool
		wantWritten  string
	}{
		{name: "equals CPUs per rank", selectBody: "2:ncpus=8:mpiprocs=4:ompthreads=2", wantWritten: "select=2:ncpus=8:mpiprocs=4:ompthreads=2"},
		{name: "unset with ranks", selectBody: "2:ncpus=8:mpiprocs=4", wantWritten: "select=2:ncpus=8:mpiprocs=4:ompthreads=2"},
		{name: "one rank equals ncpus", selectBody: "1:ncpus=4:ompthreads=4", wantWritten: "select=1:ncpus=4"},
		{name: "one rank unset", selectBody: "1:ncpus=4", wantWritten: "select=1:ncpus=4"},
		{name: "fewer threads than CPUs", selectBody: "1:ncpus=16:ompthreads=8", wantUnparsed: true},
		{name: "differs per rank", selectBody: "2:ncpus=8:mpiprocs=4:ompthreads=4", wantUnparsed: true},
		{name: "chunks differ", selectBody: "3:ncpus=8:mpiprocs=4:ompthreads=2+1:ncpus=4:mpiprocs=2:ompthreads=1", wantUnparsed: true},
		{name: "every chunk", selectBody: "3:ncpus=8:mpiprocs=4+1:ncpus=4:mpiprocs=2", wantWritten: "select=3:ncpus=8:mpiprocs=4:ompthreads=2+1:ncpus=4:mpiprocs=2:ompthreads=2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scriptPath := filepath.Join(t.TempDir(), "job.sh")
			if err := os.WriteFile(scriptPath, []byte("#!/bin/bash\n#PBS -l select="+tt.selectBody+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			pbs := newTestPbsScheduler()
			specs, err := pbs.ReadScriptSpecs(scriptPath)
			if err != nil {
				t.Fatal(err)
			}
			if tt.wantUnparsed {
				if specs.Spec != nil {
					t.Fatalf("Spec = %+v; want unparsed", specs.Spec)
				}
				return
			}
			if specs.Spec == nil {
				t.Fatal("unparsed; want a parsed spec")
			}
			out, err := pbs.CreateScriptWithSpec(&JobSpec{Name: "omp", Command: "true", Specs: specs, Metadata: map[string]string{}}, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			if want := "#PBS -l " + tt.wantWritten + "\n"; !strings.Contains(string(data), want) {
				t.Errorf("script lacks %q:\n%s", want, data)
			}
		})
	}
}

// A select resource outside the spec is kept as written in every chunk. Chunks that differ in them, or a part that is not key=value, make the script unparsed.
func TestPbsSelectExtra(t *testing.T) {
	tests := []struct {
		name         string
		selectBody   string
		wantUnparsed bool
		wantWritten  string
	}{
		{name: "gpu id", selectBody: "4:ncpus=1:ngpus=1:gpu_id=gpu0", wantWritten: "select=4:ncpus=1:ngpus=1:gpu_id=gpu0"},
		{name: "several, in order", selectBody: "1:ncpus=4:host=node1:green=true", wantWritten: "select=1:ncpus=4:host=node1:green=true"},
		{name: "with ranks", selectBody: "2:ncpus=8:mpiprocs=4:gpu_id=gpu0", wantWritten: "select=2:ncpus=8:mpiprocs=4:ompthreads=2:gpu_id=gpu0"},
		{name: "same in every chunk", selectBody: "3:ncpus=8:mpiprocs=4:host=a+1:ncpus=4:mpiprocs=2:host=a", wantWritten: "select=3:ncpus=8:mpiprocs=4:ompthreads=2:host=a+1:ncpus=4:mpiprocs=2:ompthreads=2:host=a"},
		{name: "differs across chunks", selectBody: "1:ncpus=4:host=a+1:ncpus=4:host=b", wantUnparsed: true},
		{name: "in one chunk only", selectBody: "1:ncpus=4:host=a+1:ncpus=4", wantUnparsed: true},
		{name: "not key=value", selectBody: "1:ncpus=4:green", wantUnparsed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scriptPath := filepath.Join(t.TempDir(), "job.sh")
			if err := os.WriteFile(scriptPath, []byte("#!/bin/bash\n#PBS -l select="+tt.selectBody+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			pbs := newTestPbsScheduler()
			specs, err := pbs.ReadScriptSpecs(scriptPath)
			if err != nil {
				t.Fatal(err)
			}
			if tt.wantUnparsed {
				if specs.Spec != nil {
					t.Fatalf("Spec = %+v; want unparsed", specs.Spec)
				}
				if want := "-l select=" + tt.selectBody; !slices.Contains(specs.RemainingFlags, want) {
					t.Errorf("RemainingFlags = %q; want it to hold %q", specs.RemainingFlags, want)
				}
				return
			}
			if specs.Spec == nil {
				t.Fatal("unparsed; want a parsed spec")
			}
			out, err := pbs.CreateScriptWithSpec(&JobSpec{Name: "extra", Command: "true", Specs: specs, Metadata: map[string]string{}}, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			if want := "#PBS -l " + tt.wantWritten + "\n"; !strings.Contains(string(data), want) {
				t.Errorf("script lacks %q:\n%s", want, data)
			}
		})
	}
}

// The helper's job ID keeps the server, the same ID qsub printed at submit.
func TestPbsJobIDEnvExprKeepsTheServer(t *testing.T) {
	t.Setenv("PBS_JOBID", "123[4].pbs-server")
	out, err := exec.Command("bash", "-c", `echo "`+(&PbsScheduler{}).JobIDEnvExpr()+`"`).Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(out)); got != "123[4].pbs-server" {
		t.Errorf("job ID = %q, want 123[4].pbs-server", got)
	}
}
