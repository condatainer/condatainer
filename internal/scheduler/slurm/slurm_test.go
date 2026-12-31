package slurm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/condatainer/condatainer/internal/scheduler/directive"
	"github.com/condatainer/condatainer/internal/scheduler/model"
	"github.com/condatainer/condatainer/internal/scheduler/schedulertest"
	"github.com/condatainer/condatainer/internal/settings/settingstest"
	"github.com/condatainer/condatainer/internal/testenv"
)

// A SLURM job is submitted with the whole environment. A script's own limit is
// replaced with a note, keeping the variables it added; one that already asks
// for everything is kept without a note.
func TestSlurmFullEnv(t *testing.T) {
	t.Setenv("SBATCH_EXPORT", "")
	tests := []struct {
		name       string
		flags      []string
		wantExport string
		wantNote   bool
	}{
		{"no directive", []string{"--qos=high"}, "--export=ALL", false},
		{"limited", []string{"--qos=high", "--export=NONE"}, "--export=ALL", true},
		{"limited with assignments", []string{"--export=NONE,FOO=bar,PATH"}, "--export=ALL,FOO=bar", true},
		{"already everything", []string{"--export=ALL,FOO=bar"}, "--export=ALL,FOO=bar", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			notes := schedulertest.CaptureEnvNotes(t)
			rest, export := slurmFullEnv(tt.flags)
			if export != tt.wantExport {
				t.Errorf("export = %q, want %q", export, tt.wantExport)
			}
			if slices.ContainsFunc(rest, func(f string) bool { return strings.HasPrefix(f, "--export") }) {
				t.Errorf("the script's own --export is still passed through: %v", rest)
			}
			if got := len(*notes) > 0; got != tt.wantNote {
				t.Errorf("notes = %v, want one: %v", *notes, tt.wantNote)
			}
		})
	}
}

// SBATCH_EXPORT limits the environment from outside the script, so it is
// reported too.
func TestSlurmFullEnvNotesSbatchExport(t *testing.T) {
	t.Setenv("SBATCH_EXPORT", "NONE")
	notes := schedulertest.CaptureEnvNotes(t)
	slurmFullEnv(nil)
	if len(*notes) != 1 || !strings.HasPrefix((*notes)[0], "This shell sets SBATCH_EXPORT=NONE") {
		t.Errorf("notes = %v, want one naming SBATCH_EXPORT", *notes)
	}
}

// newTestSlurmClient creates a SLURM scheduler instance for testing
// without requiring sbatch to be installed
func newTestSlurmClient() *slurmClient {
	return &slurmClient{
		sbatchBin:    "/usr/bin/sbatch", // fake path for testing
		sinfoCommand: "/usr/bin/sinfo",  // fake path for testing
		jobIDRe:      regexp.MustCompile(`Submitted batch job (\d+)`),
	}
}

func TestSlurmEmailParsing(t *testing.T) {
	tests := []struct {
		name         string
		scriptLines  []string
		wantBegin    bool
		wantEnd      bool
		wantFail     bool
		wantMailUser string
	}{
		{
			name: "BEGIN,END,FAIL",
			scriptLines: []string{
				"#!/bin/bash",
				"#SBATCH --mail-type=BEGIN,END,FAIL",
				"#SBATCH --mail-user=test@example.com",
			},
			wantBegin:    true,
			wantEnd:      true,
			wantFail:     true,
			wantMailUser: "test@example.com",
		},
		{
			name: "ALL type",
			scriptLines: []string{
				"#!/bin/bash",
				"#SBATCH --mail-type=ALL",
				"#SBATCH --mail-user=user@domain.org",
			},
			wantBegin:    true,
			wantEnd:      true,
			wantFail:     true,
			wantMailUser: "user@domain.org",
		},
		{
			name: "Only BEGIN",
			scriptLines: []string{
				"#!/bin/bash",
				"#SBATCH --mail-type=BEGIN",
			},
			wantBegin:    true,
			wantEnd:      false,
			wantFail:     false,
			wantMailUser: "",
		},
		{
			name: "Only END",
			scriptLines: []string{
				"#!/bin/bash",
				"#SBATCH --mail-type=END",
			},
			wantBegin:    false,
			wantEnd:      true,
			wantFail:     false,
			wantMailUser: "",
		},
		{
			name: "FAIL and REQUEUE",
			scriptLines: []string{
				"#!/bin/bash",
				"#SBATCH --mail-type=FAIL,REQUEUE",
			},
			wantBegin: false,
			wantEnd:   false,
			wantFail:  true,
		},
		{
			name: "NONE disables all",
			scriptLines: []string{
				"#!/bin/bash",
				"#SBATCH --mail-type=NONE",
			},
			wantBegin: false,
			wantEnd:   false,
			wantFail:  false,
		},
		{
			name: "Case insensitive",
			scriptLines: []string{
				"#!/bin/bash",
				"#SBATCH --mail-type=begin,end",
				"#SBATCH --mail-user=Test@Example.COM",
			},
			wantBegin:    true,
			wantEnd:      true,
			wantFail:     false,
			wantMailUser: "Test@Example.COM",
		},
		{
			name: "Advanced types ignored (TIME_LIMIT, ARRAY_TASKS)",
			scriptLines: []string{
				"#!/bin/bash",
				"#SBATCH --mail-type=TIME_LIMIT_80,ARRAY_TASKS,END",
			},
			wantBegin: false,
			wantEnd:   true,
			wantFail:  false,
		},
		{
			name: "No email directives",
			scriptLines: []string{
				"#!/bin/bash",
				"#SBATCH --job-name=test",
			},
			wantBegin: false,
			wantEnd:   false,
			wantFail:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Create temporary test script
			tmpDir := t.TempDir()
			scriptPath := filepath.Join(tmpDir, "test.sh")
			content := strings.Join(tt.scriptLines, "\n")
			if err := os.WriteFile(scriptPath, []byte(content), 0644); err != nil {
				t.Fatalf("Failed to create test script: %v", err)
			}

			// Parse the script

			specs, err := readSpecs(scriptPath)
			if err != nil {
				t.Fatalf("Failed to parse script: %v", err)
			}

			// Verify results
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

func TestSlurmEmailScriptGeneration(t *testing.T) {
	tests := []struct {
		name         string
		emailOnBegin bool
		emailOnEnd   bool
		emailOnFail  bool
		mailUser     string
		wantMailType string // expected mail-type value (empty = not present)
		wantMailUser string // expected mail-user value (empty = not present)
	}{
		{
			name:         "All three notifications",
			emailOnBegin: true,
			emailOnEnd:   true,
			emailOnFail:  true,
			mailUser:     "test@example.com",
			wantMailType: "BEGIN,END,FAIL",
			wantMailUser: "test@example.com",
		},
		{
			name:         "Only BEGIN and END",
			emailOnBegin: true,
			emailOnEnd:   true,
			emailOnFail:  false,
			mailUser:     "user@domain.org",
			wantMailType: "BEGIN,END",
			wantMailUser: "user@domain.org",
		},
		{
			name:         "Only END",
			emailOnBegin: false,
			emailOnEnd:   true,
			emailOnFail:  false,
			wantMailType: "END",
			wantMailUser: "",
		},
		{
			name:         "Only FAIL",
			emailOnBegin: false,
			emailOnEnd:   false,
			emailOnFail:  true,
			mailUser:     "admin@company.com",
			wantMailType: "FAIL",
			wantMailUser: "admin@company.com",
		},
		{
			name:         "No email notifications",
			emailOnBegin: false,
			emailOnEnd:   false,
			emailOnFail:  false,
			wantMailType: "",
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
					Spec: &model.ResourceSpec{
						CpusPerRank:  4,
						MemPerNodeMB: 8000,
						Time:         time.Hour,
					},
					Control: model.RuntimeConfig{
						JobName:      "test_job",
						EmailOnBegin: tt.emailOnBegin,
						EmailOnEnd:   tt.emailOnEnd,
						EmailOnFail:  tt.emailOnFail,
						MailUser:     tt.mailUser,
					},
				},
			}

			scriptPath, err := writeScript(jobSpec, tmpDir)
			if err != nil {
				t.Fatalf("Failed to create script: %v", err)
			}

			// Read the generated script
			content, err := os.ReadFile(scriptPath)
			if err != nil {
				t.Fatalf("Failed to read generated script: %v", err)
			}
			scriptContent := string(content)

			// Check mail-type directive
			if tt.wantMailType != "" {
				expectedLine := "#SBATCH --mail-type=" + tt.wantMailType
				if !strings.Contains(scriptContent, expectedLine) {
					t.Errorf("Script missing expected line: %q\nScript content:\n%s", expectedLine, scriptContent)
				}
			} else {
				// Should not contain mail-type
				if strings.Contains(scriptContent, "--mail-type=") {
					t.Errorf("Script should not contain --mail-type directive\nScript content:\n%s", scriptContent)
				}
			}

			// Check mail-user directive
			if tt.wantMailUser != "" {
				expectedLine := "#SBATCH --mail-user=" + tt.wantMailUser
				if !strings.Contains(scriptContent, expectedLine) {
					t.Errorf("Script missing expected line: %q\nScript content:\n%s", expectedLine, scriptContent)
				}
			} else {
				// Should not contain mail-user
				if strings.Contains(scriptContent, "--mail-user=") {
					t.Errorf("Script should not contain --mail-user directive\nScript content:\n%s", scriptContent)
				}
			}
		})
	}
}

func TestSlurmEmailRoundTrip(t *testing.T) {
	// Test that parsing and generating produces consistent results
	tmpDir := t.TempDir()

	// Create a script with email directives
	originalScript := `#!/bin/bash
#SBATCH --job-name=email_test
#SBATCH --cpus-per-task=8
#SBATCH --mem=16G
#SBATCH --time=02:00:00
#SBATCH --mail-type=BEGIN,END,FAIL
#SBATCH --mail-user=roundtrip@example.com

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

	// Read the generated script
	content, err := os.ReadFile(newScriptPath)
	if err != nil {
		t.Fatalf("Failed to read generated script: %v", err)
	}
	scriptContent := string(content)

	// Verify the generated script contains the email directives
	if !strings.Contains(scriptContent, "#SBATCH --mail-type=BEGIN,END,FAIL") {
		t.Errorf("Generated script missing mail-type directive:\n%s", scriptContent)
	}
	if !strings.Contains(scriptContent, "#SBATCH --mail-user=roundtrip@example.com") {
		t.Errorf("Generated script missing mail-user directive:\n%s", scriptContent)
	}
	if !strings.Contains(scriptContent, "#SBATCH --time=02:00:00") {
		t.Errorf("Generated script missing time directive:\n%s", scriptContent)
	}

	// Verify NO duplicates - count occurrences
	mailTypeCount := strings.Count(scriptContent, "--mail-type=")
	mailUserCount := strings.Count(scriptContent, "--mail-user=")
	timeCount := strings.Count(scriptContent, "--time=")
	if mailTypeCount != 1 {
		t.Errorf("Expected exactly 1 --mail-type directive, found %d:\n%s", mailTypeCount, scriptContent)
	}
	if mailUserCount != 1 {
		t.Errorf("Expected exactly 1 --mail-user directive, found %d:\n%s", mailUserCount, scriptContent)
	}
	if timeCount != 1 {
		t.Errorf("Expected exactly 1 --time directive, found %d:\n%s", timeCount, scriptContent)
	}
}

// Test that scheduler uses outputDir for log files
func TestSlurmCreateScriptUsesOutputDir(t *testing.T) {
	tmpOutputDir := t.TempDir()

	jobSpec := &model.JobSpec{
		Name:    "test/job",
		Command: "echo 'hello'",
		Specs: &model.ScriptSpecs{
			RemainingFlags: []string{},
			Spec: &model.ResourceSpec{
				CpusPerRank: 1,
			},
		},
	}

	scriptPath, err := writeScript(jobSpec, tmpOutputDir)
	if err != nil {
		t.Fatalf("writeScript failed: %v", err)
	}

	// Ensure the generated script uses outputDir for logs
	logPath := filepath.Join(tmpOutputDir, "test--job.log")
	content, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatalf("Failed to read generated script: %v", err)
	}
	if !strings.Contains(string(content), fmt.Sprintf("--output=%s", logPath)) {
		t.Errorf("Generated script does not contain expected output path %s\nScript:\n%s", logPath, string(content))
	}
}

func TestSlurmResourceParsing(t *testing.T) {
	tests := []struct {
		name            string
		lines           []string
		wantCpus        int
		wantMemMB       int64
		wantMemPerCpuMB int64
		wantTime        time.Duration
		wantGpu         *model.GpuSpec
	}{
		{
			name: "basic resources",
			lines: []string{
				"#!/bin/bash",
				"#SBATCH --job-name=testjob",
				"#SBATCH --cpus-per-task=8",
				"#SBATCH --mem=16G",
				"#SBATCH --time=02:00:00",
			},
			wantCpus:  8,
			wantMemMB: 16 * 1024,
			wantTime:  2 * time.Hour,
		},
		{
			name: "short flags",
			lines: []string{
				"#!/bin/bash",
				"#SBATCH -J testjob",
				"#SBATCH -c 4",
				"#SBATCH -t 01:30:00",
			},
			wantCpus: 4,
			wantTime: time.Hour + 30*time.Minute,
		},
		{
			name: "memory in MB",
			lines: []string{
				"#!/bin/bash",
				"#SBATCH --mem=4096M",
			},
			wantCpus:  1, // default
			wantMemMB: 4096,
		},
		{
			name: "GPU gres",
			lines: []string{
				"#!/bin/bash",
				"#SBATCH --cpus-per-task=8",
				"#SBATCH --gres=gpu:a100:2",
			},
			wantCpus: 8,
			wantGpu:  &model.GpuSpec{Type: "a100", Count: 2},
		},
		{
			name: "GPU gpus flag",
			lines: []string{
				"#!/bin/bash",
				"#SBATCH --gpus=v100:4",
			},
			wantCpus: 1, // default
			wantGpu:  &model.GpuSpec{Type: "v100", Count: 4},
		},
		{
			name: "GPU gpus-per-node",
			lines: []string{
				"#!/bin/bash",
				"#SBATCH --gpus-per-node=2",
			},
			wantCpus: 1, // default
			wantGpu:  &model.GpuSpec{Type: "gpu", Count: 2},
		},
		{
			name: "time with days",
			lines: []string{
				"#!/bin/bash",
				"#SBATCH --time=1-12:00:00",
			},
			wantCpus: 1, // default
			wantTime: 36 * time.Hour,
		},
		{
			// SLURM reads two fields as minutes:seconds, and days-hours as days and hours.
			name:     "time in minutes and seconds",
			lines:    []string{"#!/bin/bash", "#SBATCH --time=30:00"},
			wantCpus: 1,
			wantTime: 30 * time.Minute,
		},
		{
			name:     "time in days and hours",
			lines:    []string{"#!/bin/bash", "#SBATCH --time=2-12"},
			wantCpus: 1,
			wantTime: 60 * time.Hour,
		},
		{
			name: "full job script",
			lines: []string{
				"#!/bin/bash",
				"#SBATCH --job-name=myjob",
				"#SBATCH --cpus-per-task=16",
				"#SBATCH --mem=64G",
				"#SBATCH --time=12:00:00",
				"#SBATCH --gres=gpu:h100:4",
				"#SBATCH --mail-type=ALL",
				"#SBATCH --mail-user=user@example.com",
			},
			wantCpus:  16,
			wantMemMB: 64 * 1024,
			wantTime:  12 * time.Hour,
			wantGpu:   &model.GpuSpec{Type: "h100", Count: 4},
		},
		{
			name: "no resource directives (defaults)",
			lines: []string{
				"#!/bin/bash",
				"echo hello",
			},
			wantCpus: 1, // default
		},
		{
			name: "mem-per-cpu stored as MemPerCpuMB",
			lines: []string{
				"#!/bin/bash",
				"#SBATCH --cpus-per-task=4",
				"#SBATCH --mem-per-cpu=2G",
			},
			wantCpus:        4,
			wantMemPerCpuMB: 2 * 1024,
		},
		{
			name: "mem-per-cpu MB unit",
			lines: []string{
				"#!/bin/bash",
				"#SBATCH --mem-per-cpu=512M",
			},
			wantCpus:        1, // default
			wantMemPerCpuMB: 512,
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

			if specs.Spec.CpusPerRank != tt.wantCpus {
				t.Errorf("CpusPerRank = %d; want %d", specs.Spec.CpusPerRank, tt.wantCpus)
			}
			if tt.wantMemMB > 0 && specs.Spec.MemPerNodeMB != tt.wantMemMB {
				t.Errorf("MemPerNodeMB = %d; want %d", specs.Spec.MemPerNodeMB, tt.wantMemMB)
			}
			if tt.wantMemPerCpuMB > 0 && specs.Spec.MemPerCpuMB != tt.wantMemPerCpuMB {
				t.Errorf("MemPerCpuMB = %d; want %d", specs.Spec.MemPerCpuMB, tt.wantMemPerCpuMB)
			}
			if tt.wantMemPerCpuMB > 0 && specs.Spec.MemPerNodeMB != 0 {
				t.Errorf("MemPerNodeMB should be 0 when MemPerCpuMB is set, got %d", specs.Spec.MemPerNodeMB)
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

func TestSlurmNtasksParsing(t *testing.T) {
	tests := []struct {
		name             string
		lines            []string
		wantRanks        int
		wantRanksPerNode int // -1 = don't check
		wantNodes        int
		wantUnparsed     bool
	}{
		{
			name: "--ntasks evenly divisible by --nodes",
			lines: []string{
				"#!/bin/bash",
				"#SBATCH --nodes=4",
				"#SBATCH --ntasks=16",
			},
			wantRanks:        16,
			wantRanksPerNode: 4,
			wantNodes:        4,
		},
		{
			name: "--ntasks not divisible by --nodes: uses ceiling for RanksPerNode",
			lines: []string{
				"#!/bin/bash",
				"#SBATCH --nodes=4",
				"#SBATCH --ntasks=37",
			},
			wantRanks:        37,
			wantRanksPerNode: 10, // ceiling(37/4) = 10
			wantNodes:        4,
			wantUnparsed:     false,
		},
		{
			name: "--ntasks not divisible by --nodes: unparsed with gpu",
			lines: []string{
				"#!/bin/bash",
				"#SBATCH --nodes=4",
				"#SBATCH --ntasks=37",
				"#SBATCH --gpus=2",
			},
			wantUnparsed: true,
		},
		{
			name: "--ntasks without --nodes",
			lines: []string{
				"#!/bin/bash",
				"#SBATCH --ntasks=8",
			},
			// No --nodes: free distribution; RanksPerNode=0 (not constrained)
			wantRanks:        8,
			wantRanksPerNode: 0,
		},
		{
			name: "--ntasks-per-node only (no --ntasks)",
			lines: []string{
				"#!/bin/bash",
				"#SBATCH --nodes=4",
				"#SBATCH --ntasks-per-node=8",
			},
			wantRanks:        0, // not set via --ntasks
			wantRanksPerNode: 8,
			wantNodes:        4,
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
				t.Fatalf("readSpecs failed: %v", err)
			}

			if tt.wantUnparsed {
				if specs.Spec != nil {
					t.Errorf("Spec = non-nil; want nil (unparsed)")
				}
				return
			}

			if specs.Spec == nil {
				t.Fatal("Spec is nil; want non-nil")
			}
			if tt.wantRanks > 0 && specs.Spec.Ranks != tt.wantRanks {
				t.Errorf("Ranks = %d; want %d", specs.Spec.Ranks, tt.wantRanks)
			}
			if tt.wantRanks == 0 && specs.Spec.Ranks != 0 {
				t.Errorf("Ranks = %d; want 0 (not set)", specs.Spec.Ranks)
			}
			if tt.wantRanksPerNode >= 0 && specs.Spec.RanksPerNode != tt.wantRanksPerNode {
				t.Errorf("RanksPerNode = %d; want %d", specs.Spec.RanksPerNode, tt.wantRanksPerNode)
			}
			if tt.wantNodes > 0 && specs.Spec.Nodes != tt.wantNodes {
				t.Errorf("Nodes = %d; want %d", specs.Spec.Nodes, tt.wantNodes)
			}
		})
	}
}

// A SLURM time is read with SLURM's meaning: two fields are minutes and seconds, days-hours is days and hours.
func TestReadSlurmTime(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"02:30:00":   2*time.Hour + 30*time.Minute,
		"10:30":      10*time.Minute + 30*time.Second,
		"90":         90 * time.Minute,
		"1-12:00:00": 36 * time.Hour,
		"2-12":       60 * time.Hour,
		"2-12:30":    60*time.Hour + 30*time.Minute,
		"7-00:00:00": 168 * time.Hour,
	} {
		if got, err := readSlurmTime(in); err != nil || got != want {
			t.Errorf("readSlurmTime(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "infinite", "1:2:3:4", "x-1"} {
		if _, err := readSlurmTime(in); err == nil {
			t.Errorf("readSlurmTime(%q) is not an error", in)
		}
	}
}

func TestSlurmReadsAScript(t *testing.T) {
	tmpDir := t.TempDir()

	script := `#!/bin/bash
#SBATCH --job-name=testjob
#SBATCH --cpus-per-task=4
#SBATCH --mem=8G
#SBATCH --time=02:00:00
#SBATCH --gres=gpu:a100:1
#SBATCH --mail-type=END
#SBATCH --mail-user=user@example.com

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
	if specs.Spec.CpusPerRank != 4 {
		t.Errorf("CpusPerRank = %d; want 4", specs.Spec.CpusPerRank)
	}
	if specs.Spec.MemPerNodeMB != 8*1024 {
		t.Errorf("MemPerNodeMB = %d; want %d", specs.Spec.MemPerNodeMB, 8*1024)
	}
	if specs.Spec.Gpu == nil || specs.Spec.Gpu.Count != 1 || specs.Spec.Gpu.Type != "a100" {
		t.Errorf("Gpu = %+v; want a100 x 1", specs.Spec.Gpu)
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

func TestSlurmJobResources(t *testing.T) {

	t.Run("not in job", func(t *testing.T) {
		testenv.ClearJobEnvFor(t)
		if res := Kind.Resources(); res != nil {
			t.Fatalf("expected nil, got %+v", res)
		}
	})

	t.Run("full resources", func(t *testing.T) {
		testenv.ClearJobEnvFor(t)
		t.Setenv("SLURM_JOB_ID", "12345")
		t.Setenv("SLURM_CPUS_PER_TASK", "16")
		t.Setenv("SLURM_MEM_PER_NODE", "8192")
		t.Setenv("CUDA_VISIBLE_DEVICES", "0,1")

		res := Kind.Resources()
		if res == nil {
			t.Fatal("expected non-nil")
		}
		if res.CpusPerRank != 16 {
			t.Errorf("CpusPerRank = %d; want 16", res.CpusPerRank)
		}
		if res.MemPerNodeMB != 8192 {
			t.Errorf("MemPerNodeMB = %d; want 8192", res.MemPerNodeMB)
		}
		if res.Gpu == nil || res.Gpu.Count != 2 {
			t.Errorf("Gpu.Count = %v; want 2", res.Gpu)
		}
	})

	t.Run("memory per CPU wins over the per-node figure", func(t *testing.T) {
		testenv.ClearJobEnvFor(t)
		t.Setenv("SLURM_JOB_ID", "12345")
		t.Setenv("SLURM_CPUS_PER_TASK", "2")
		t.Setenv("SLURM_MEM_PER_CPU", "1024")
		t.Setenv("SLURM_MEM_PER_NODE", "16384")

		res := Kind.Resources()
		if res == nil || res.MemPerCpuMB != 1024 || res.MemPerNodeMB != 0 || res.GetMemPerRankMB() != 2048 {
			t.Errorf("res = %+v", res)
		}
	})

	t.Run("partial data", func(t *testing.T) {
		testenv.ClearJobEnvFor(t)
		t.Setenv("SLURM_JOB_ID", "12345")
		t.Setenv("SLURM_CPUS_PER_TASK", "4")

		res := Kind.Resources()
		if res == nil {
			t.Fatal("expected non-nil")
		}
		if res.CpusPerRank != 4 {
			t.Errorf("CpusPerRank = %d; want 4", res.CpusPerRank)
		}
		if res.MemPerNodeMB != 0 {
			t.Errorf("MemPerNodeMB should be 0 (not set), got %d", res.MemPerNodeMB)
		}
		if res.Gpu != nil {
			t.Errorf("Gpu should be nil, got %+v", res.Gpu)
		}
	})

	t.Run("invalid values", func(t *testing.T) {
		testenv.ClearJobEnvFor(t)
		t.Setenv("SLURM_JOB_ID", "12345")
		t.Setenv("SLURM_CPUS_PER_TASK", "not-a-number")
		t.Setenv("SLURM_MEM_PER_NODE", "-100")

		res := Kind.Resources()
		if res == nil {
			t.Fatal("expected non-nil")
		}
		if res.CpusPerRank != 0 {
			t.Errorf("CpusPerRank should be 0 for invalid value, got %d", res.CpusPerRank)
		}
		if res.MemPerNodeMB != 0 {
			t.Errorf("MemPerNodeMB should be 0 for negative value, got %d", res.MemPerNodeMB)
		}
	})
}

func TestSlurmNodeTaskParsing(t *testing.T) {

	tests := []struct {
		name             string
		lines            []string
		wantNodes        int
		wantRanksPerNode int
		wantCpus         int
	}{
		{
			name: "all specified",
			lines: []string{
				"#!/bin/bash",
				"#SBATCH --nodes=4",
				"#SBATCH --ntasks=16",
				"#SBATCH --cpus-per-task=4",
			},
			// ntasks=16, nodes=4 => RanksPerNode = 16/4 = 4
			wantNodes: 4, wantRanksPerNode: 4, wantCpus: 4,
		},
		{
			name: "short flags",
			lines: []string{
				"#!/bin/bash",
				"#SBATCH -N 3",
				"#SBATCH -n 12",
				"#SBATCH -c 2",
			},
			// ntasks=12, nodes=3 => RanksPerNode = 12/3 = 4
			wantNodes: 3, wantRanksPerNode: 4, wantCpus: 2,
		},
		{
			name: "ntasks-per-node",
			lines: []string{
				"#!/bin/bash",
				"#SBATCH --nodes=2",
				"#SBATCH --ntasks-per-node=8",
				"#SBATCH --cpus-per-task=4",
			},
			// ntasks-per-node=8 => RanksPerNode = 8
			wantNodes: 2, wantRanksPerNode: 8, wantCpus: 4,
		},
		{
			name: "ntasks overrides ntasks-per-node",
			lines: []string{
				"#!/bin/bash",
				"#SBATCH --nodes=2",
				"#SBATCH --ntasks=10",
				"#SBATCH --ntasks-per-node=8",
			},
			// ntasks=10 overrides, nodes=2 => ntasks=10, explicit per-node preserved
			wantNodes: 2, wantRanksPerNode: 8, wantCpus: 1,
		},
		{
			name: "ntasks only",
			lines: []string{
				"#!/bin/bash",
				"#SBATCH --ntasks=8",
			},
			// ntasks=8, no --nodes: free distribution; RanksPerNode=0
			wantNodes: 0, wantRanksPerNode: 0, wantCpus: 1,
		},
		{
			name: "defaults when no node/task flags",
			lines: []string{
				"#!/bin/bash",
				"#SBATCH --mem=8G",
			},
			// defaults
			wantNodes: 0, wantRanksPerNode: 0, wantCpus: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpFile := filepath.Join(t.TempDir(), "test.sh")
			os.WriteFile(tmpFile, []byte(strings.Join(tt.lines, "\n")), 0644)
			specs, err := readSpecs(tmpFile)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if specs.Spec == nil {
				t.Fatal("Spec is nil; want non-nil")
			}
			if specs.Spec.Nodes != tt.wantNodes {
				t.Errorf("Nodes = %d; want %d", specs.Spec.Nodes, tt.wantNodes)
			}
			if specs.Spec.RanksPerNode != tt.wantRanksPerNode {
				t.Errorf("RanksPerNode = %d; want %d", specs.Spec.RanksPerNode, tt.wantRanksPerNode)
			}
			if specs.Spec.CpusPerRank != tt.wantCpus {
				t.Errorf("CpusPerRank = %d; want %d", specs.Spec.CpusPerRank, tt.wantCpus)
			}
		})
	}
}

func TestSlurmNodeTaskScriptGeneration(t *testing.T) {
	outputDir := t.TempDir()

	jobSpec := &model.JobSpec{
		Name:    "test-job",
		Command: "echo hello",
		Specs: &model.ScriptSpecs{
			Spec: &model.ResourceSpec{
				CpusPerRank:  4,
				RanksPerNode: 4, // 16 total tasks / 4 nodes = 4 tasks per node
				Nodes:        4,
				MemPerNodeMB: 8192,
				Time:         2 * time.Hour,
			},
			Control: model.RuntimeConfig{
				JobName: "test-job",
			},
		},
	}

	scriptPath, err := writeScript(jobSpec, outputDir)
	if err != nil {
		t.Fatalf("writeScript failed: %v", err)
	}

	content, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatalf("failed to read script: %v", err)
	}

	script := string(content)
	if !strings.Contains(script, "#SBATCH --nodes=4") {
		t.Error("script should contain --nodes=4")
	}
	if !strings.Contains(script, "#SBATCH --cpus-per-task=4") {
		t.Error("script should contain --cpus-per-task=4")
	}
	// Should not contain original raw flags duplicated
	count := strings.Count(script, "--nodes=")
	if count != 1 {
		t.Errorf("--nodes= appears %d times; want 1", count)
	}
}

func TestSlurmNodeTaskRoundTrip(t *testing.T) {

	// Create a script with node/task directives
	// nodes=4, ntasks=16 => RanksPerNode = 16/4 = 4
	lines := []string{
		"#!/bin/bash",
		"#SBATCH --nodes=4",
		"#SBATCH --ntasks=16",
		"#SBATCH --cpus-per-task=4",
		"#SBATCH --mem=8G",
		"#SBATCH --time=2:00:00",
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
	if specs.Spec.Nodes != 4 || specs.Spec.RanksPerNode != 4 || specs.Spec.CpusPerRank != 4 {
		t.Fatalf("parse mismatch: Nodes=%d RanksPerNode=%d CpusPerRank=%d",
			specs.Spec.Nodes, specs.Spec.RanksPerNode, specs.Spec.CpusPerRank)
	}

	// Generate
	outputDir := t.TempDir()
	jobSpec := &model.JobSpec{
		Name:    "roundtrip",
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
		t.Fatal("re-parsed Spec is nil; want non-nil")
	}
	if specs2.Spec.Nodes != 4 {
		t.Errorf("round-trip Nodes = %d; want 4", specs2.Spec.Nodes)
	}
	if specs2.Spec.RanksPerNode != 4 {
		t.Errorf("round-trip RanksPerNode = %d; want 4", specs2.Spec.RanksPerNode)
	}
	if specs2.Spec.CpusPerRank != 4 {
		t.Errorf("round-trip CpusPerRank = %d; want 4", specs2.Spec.CpusPerRank)
	}

	// Check no duplicates
	content, _ := os.ReadFile(scriptPath)
	script := string(content)
	if strings.Count(script, "--nodes=") != 1 {
		t.Error("--nodes= should appear exactly once")
	}
	if strings.Count(script, "--cpus-per-task=") != 1 {
		t.Error("--cpus-per-task= should appear exactly once")
	}
}

func TestSlurmDirectivesWithComments(t *testing.T) {
	tmpDir := t.TempDir()
	tmpFile := filepath.Join(tmpDir, "test.sh")

	script := `#!/bin/bash
#SBATCH --job-name=test_job  # This is a comment
#SBATCH --cpus-per-task=8 # Number of CPUs
#SBATCH --mem=16G#No space before comment
#SBATCH --time=02:00:00   #   Time limit with spaces
#SBATCH --output=out.log # Output file

echo "hello"
`
	if err := os.WriteFile(tmpFile, []byte(script), 0644); err != nil {
		t.Fatalf("failed to create test script: %v", err)
	}

	specs, err := readSpecs(tmpFile)
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}

	// Verify that comments were stripped and values parsed correctly
	if specs.Control.JobName != "test_job" {
		t.Errorf("JobName = %q; want %q", specs.Control.JobName, "test_job")
	}
	if specs.Spec == nil {
		t.Fatal("Spec is nil; want non-nil")
	}
	if specs.Spec.CpusPerRank != 8 {
		t.Errorf("CpusPerRank = %d; want 8", specs.Spec.CpusPerRank)
	}
	if specs.Spec.MemPerNodeMB != 16*1024 {
		t.Errorf("MemPerNodeMB = %d; want %d", specs.Spec.MemPerNodeMB, 16*1024)
	}
	if specs.Spec.Time != 2*time.Hour {
		t.Errorf("Time = %v; want %v", specs.Spec.Time, 2*time.Hour)
	}
	wantStdout := "out.log"
	if specs.Control.Stdout != wantStdout {
		t.Errorf("Stdout = %q; want %q", specs.Control.Stdout, wantStdout)
	}
}

func TestSlurmEmitMemPerCpuRoundTrip(t *testing.T) {

	// Parse a script with --mem-per-cpu
	lines := []string{
		"#!/bin/bash",
		"#SBATCH --nodes=2",
		"#SBATCH --ntasks-per-node=4",
		"#SBATCH --cpus-per-task=2",
		"#SBATCH --mem-per-cpu=1G",
		"#SBATCH --time=1:00:00",
		"echo hello",
	}
	tmpFile := filepath.Join(t.TempDir(), "input.sh")
	os.WriteFile(tmpFile, []byte(strings.Join(lines, "\n")), 0644)

	specs, err := readSpecs(tmpFile)
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if specs.Spec == nil {
		t.Fatal("Spec is nil")
	}
	if specs.Spec.MemPerCpuMB != 1024 {
		t.Errorf("MemPerCpuMB = %d; want 1024", specs.Spec.MemPerCpuMB)
	}
	if specs.Spec.MemPerNodeMB != 0 {
		t.Errorf("MemPerNodeMB should be 0 when --mem-per-cpu is set, got %d", specs.Spec.MemPerNodeMB)
	}

	// Generate the script
	outputDir := t.TempDir()
	jobSpec := &model.JobSpec{
		Name:    "mem-per-cpu-test",
		Command: "echo hello",
		Specs:   specs,
	}
	scriptPath, err := writeScript(jobSpec, outputDir)
	if err != nil {
		t.Fatalf("generate failed: %v", err)
	}

	content, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatalf("read failed: %v", err)
	}
	script := string(content)

	// Generated script should use --mem-per-cpu, not --mem
	if !strings.Contains(script, "--mem-per-cpu=") {
		t.Errorf("generated script should contain --mem-per-cpu=, got:\n%s", script)
	}
	if strings.Contains(script, "#SBATCH --mem=") {
		t.Errorf("generated script should not contain --mem= when MemPerCpuMB is set, got:\n%s", script)
	}

	// Re-parse to verify round-trip
	specs2, err := readSpecs(scriptPath)
	if err != nil {
		t.Fatalf("re-parse failed: %v", err)
	}
	if specs2.Spec == nil {
		t.Fatal("re-parsed Spec is nil")
	}
	if specs2.Spec.MemPerCpuMB != 1024 {
		t.Errorf("round-trip MemPerCpuMB = %d; want 1024", specs2.Spec.MemPerCpuMB)
	}
}

func TestCreateScriptSkipsMemWhenSlurmEmitMemDisabled(t *testing.T) {
	settingstest.Override(t, "scheduler.slurm.emit_mem", "false")

	tmpDir := t.TempDir()
	jobSpec := &model.JobSpec{
		Name: "test-no-mem",
		Specs: &model.ScriptSpecs{
			Spec: &model.ResourceSpec{
				Nodes:        1,
				CpusPerRank:  4,
				MemPerNodeMB: 16384,
				Time:         12 * time.Hour,
			},
		},
	}

	scriptPath, err := writeScript(jobSpec, tmpDir)
	if err != nil {
		t.Fatalf("writeScript failed: %v", err)
	}
	content, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatalf("failed to read script: %v", err)
	}
	script := string(content)
	if strings.Contains(script, "#SBATCH --mem=") {
		t.Errorf("script should not contain --mem= when emit_mem is false, got:\n%s", script)
	}
	if !strings.Contains(script, "#SBATCH --cpus-per-task=4") {
		t.Errorf("script should still contain --cpus-per-task=4")
	}
}

func TestSlurmJobExecCommand(t *testing.T) {
	s := newTestSlurmClient()
	if _, err := s.JobExecCommand("7"); !errors.Is(err, model.ErrExecUnsupported) {
		t.Fatalf("without srun: err = %v, want ErrExecUnsupported", err)
	}
	s.srunCommand = "/usr/bin/srun"
	got, err := s.JobExecCommand("7")
	want := "/usr/bin/srun --jobid 7 --overlap --nodes=1 --ntasks=1"
	if err != nil || strings.Join(got, " ") != want {
		t.Fatalf("JobExecCommand = %v, %v; want %q", got, err, want)
	}
}

func TestParseSinfoPartitions(t *testing.T) {
	out := `cpubase_interac|up|8:00:00|1-infinite|192|766000|(null)|702
cpubackfill*|up|1-00:00:00|1-infinite|192|766000+|(null)|709
gpubase_bynode_b4|up|3-00:00:00|1-infinite|112|2048000|gpu:h100:8|6
gpubase_bynode_b4|up|3-00:00:00|1-infinite|112|2048000|gpu:nvidia_h100_80gb_hbm3_3g.40gb:8(S:0-3),gpu:nvidia_h100_80gb_hbm3_1g.10gb:16(S:0-3)|5
gpubase_bynode_b4|up|3-00:00:00|1-infinite|96|507000|gpu:mi300a:4|3
gpubase_bynode_b4|up|3-00:00:00|1-infinite|96|507000|gpu:mi300a:4(S:0-3)|1
retired|down|1:00:00|1-4|8|1000|(null)|3
`
	limits, gpus := parseSinfoPartitions(out)

	var names []string
	byName := map[string]model.ResourceLimits{}
	for _, l := range limits {
		names = append(names, l.Partition)
		byName[l.Partition] = l
	}
	if got := strings.Join(names, ","); got != "cpubase_interac,cpubackfill,gpubase_bynode_b4,retired" {
		t.Fatalf("partitions = %s, want sinfo order without the default mark", got)
	}

	interac := byName["cpubase_interac"]
	if interac.State != "up" || interac.Default || interac.MaxTime != 8*time.Hour || interac.MaxNodes != 0 ||
		interac.Nodes != 702 || interac.MaxCpusPerNode != 192 || interac.MaxMemMBPerNode != 766000 {
		t.Errorf("cpubase_interac = %+v", interac)
	}
	if len(interac.NodeTypes) != 1 || interac.NodeTypes[0].Nodes != 702 || interac.NodeTypes[0].MemLowerBound {
		t.Errorf("cpubase_interac node types = %+v", interac.NodeTypes)
	}

	backfill := byName["cpubackfill"]
	if !backfill.Default || backfill.MaxTime != 24*time.Hour || backfill.MaxMemMBPerNode != 766000 ||
		!backfill.MemLowerBound || backfill.CpusLowerBound || !backfill.NodeTypes[0].MemLowerBound {
		t.Errorf("cpubackfill = %+v", backfill)
	}

	retired := byName["retired"]
	if retired.IsUp() || retired.MaxNodes != 4 {
		t.Errorf("retired = %+v", retired)
	}

	gpu := byName["gpubase_bynode_b4"]
	if gpu.Nodes != 15 || gpu.MaxCpusPerNode != 112 || gpu.MaxMemMBPerNode != 2048000 || gpu.MaxGpus != 48+40+80+16 {
		t.Errorf("gpubase_bynode_b4 = %+v", gpu)
	}
	want := []model.NodeType{
		{Nodes: 6, Cpus: 112, MemMB: 2048000, Gpus: []model.NodeGpu{{Type: "h100", PerNode: 8}}},
		{Nodes: 5, Cpus: 112, MemMB: 2048000, Gpus: []model.NodeGpu{
			{Type: "nvidia_h100_80gb_hbm3_3g.40gb", PerNode: 8}, {Type: "nvidia_h100_80gb_hbm3_1g.10gb", PerNode: 16}}},
		{Nodes: 4, Cpus: 96, MemMB: 507000, Gpus: []model.NodeGpu{{Type: "mi300a", PerNode: 4}}},
	}
	if !reflect.DeepEqual(gpu.NodeTypes, want) {
		t.Errorf("gpubase_bynode_b4 node types = %+v\nwant %+v", gpu.NodeTypes, want)
	}

	totals := map[string]int{}
	for _, g := range gpus {
		if g.Partition != "gpubase_bynode_b4" {
			t.Errorf("unexpected gpu entry %+v", g)
		}
		totals[g.Type] = g.Total
	}
	wantTotals := map[string]int{
		"h100": 48, "mi300a": 16,
		"nvidia_h100_80gb_hbm3_3g.40gb": 40, "nvidia_h100_80gb_hbm3_1g.10gb": 80,
	}
	if !reflect.DeepEqual(totals, wantTotals) {
		t.Errorf("gpu totals = %v, want %v", totals, wantTotals)
	}
}

func TestParseSinfoKeepsEachMemorySize(t *testing.T) {
	out := `cpularge_bycore_b1|up|3:00:00|1-infinite|192|766000|(null)|203
cpularge_bycore_b1|up|3:00:00|1-infinite|192|6144000|(null)|10
general*|up|infinite|1-infinite|64|524072|(null)|1
general*|up|infinite|1-infinite|64|523547|(null)|1
`
	limits, _ := parseSinfoPartitions(out)
	if len(limits) != 2 {
		t.Fatalf("partitions = %+v", limits)
	}

	large := limits[0]
	wantLarge := []model.NodeType{
		{Nodes: 203, Cpus: 192, MemMB: 766000},
		{Nodes: 10, Cpus: 192, MemMB: 6144000},
	}
	if !reflect.DeepEqual(large.NodeTypes, wantLarge) || large.Nodes != 213 || large.MaxMemMBPerNode != 6144000 || large.MemLowerBound {
		t.Errorf("memory sizes 8x apart = %+v, want two exact node types", large)
	}

	general := limits[1]
	wantGeneral := []model.NodeType{
		{Nodes: 1, Cpus: 64, MemMB: 524072},
		{Nodes: 1, Cpus: 64, MemMB: 523547},
	}
	if !reflect.DeepEqual(general.NodeTypes, wantGeneral) || general.MaxMemMBPerNode != 524072 || general.MemLowerBound {
		t.Errorf("memory sizes within 10%% = %+v, want an exact node type for each", general)
	}
}

func TestParseSinfoNodeStates(t *testing.T) {
	out := `cpu*|up|infinite|1-infinite|64|256000|(null)|10/5/3/18
cpu*|up|infinite|1-infinite|64|260000|(null)|2/0/0/2
gpu|up|infinite|1-infinite|64|256000|(null)|0/0/4/4
plain|up|infinite|1-infinite|8|1000|(null)|7
`
	limits, _ := parseSinfoPartitions(out)
	up := func(l model.ResourceLimits) string {
		if l.NodeTypes[0].NodesUp == nil {
			return "unreported"
		}
		return fmt.Sprintf("%d/%d", *l.NodeTypes[0].NodesUp, l.NodeTypes[0].Nodes)
	}
	got := []string{up(limits[0]), up(limits[1]), up(limits[2])}
	if want := []string{"15/18", "0/4", "unreported"}; !reflect.DeepEqual(got, want) {
		t.Errorf("up/total = %v, want %v: allocated and idle are up", got, want)
	}

	// Rows of one node type add up.
	limits, _ = parseSinfoPartitions("a|up|infinite|1-infinite|8|1000|gpu:t4:2(S:0)|1/1/0/2\na|up|infinite|1-infinite|8|1000|gpu:t4:2|0/0/1/1\n")
	if types := limits[0].NodeTypes; len(types) != 1 || types[0].Nodes != 3 || *types[0].NodesUp != 2 {
		t.Errorf("rows of one type = %+v", types)
	}
}

func TestParseSinfoIdleCounts(t *testing.T) {
	out := `cpu*|up|infinite|1-infinite|64|256000|(null)|10/5/3/18|400/412/64/876
cpu*|up|infinite|1-infinite|64|256000|(null)|1/2/0/3|10/20/0/30
gpu|up|infinite|1-infinite|64|256000|(null)|4/0/0/4|0/0/0/256
plain|up|infinite|1-infinite|8|1000|(null)|7|56
old|up|infinite|1-infinite|8|1000|(null)|2/1/0/3
`
	limits, _ := parseSinfoPartitions(out)
	figure := func(p *int) string {
		if p == nil {
			return "unreported"
		}
		return fmt.Sprint(*p)
	}
	var got []string
	for _, l := range limits {
		t0 := l.NodeTypes[0]
		got = append(got, fmt.Sprintf("%s: nodes %s, cpus %s/%s", l.Partition, figure(t0.NodesIdle), figure(t0.CpusIdle), figure(t0.CpusTotal)))
	}
	want := []string{
		"cpu: nodes 7, cpus 432/906", // rows of one node type add up
		"gpu: nodes 0, cpus 0/256",   // an idle count of 0 is a figure
		"plain: nodes unreported, cpus unreported/unreported",
		"old: nodes 1, cpus unreported/unreported", // a format with no CPU column
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("idle figures = %q, want %q", got, want)
	}
}

func TestClusterInfoReturnsSinfoFailure(t *testing.T) {
	s := &slurmClient{sinfoCommand: "false"}
	if _, err := s.ClusterInfo(context.Background()); err == nil {
		t.Fatal("a failed sinfo call must be returned")
	}
	if s.cachedClusterInfo != nil {
		t.Error("a failed sinfo call must not be cached")
	}
}

func TestSinfoIgnoresUserDefaults(t *testing.T) {
	fake := filepath.Join(t.TempDir(), "sinfo")
	script := "#!/bin/sh\n[ -n \"${SINFO_PARTITION+x}\" ] && exit 0\necho 'open|up|infinite|1-infinite|8|1000|(null)|1/0/0/1'\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SINFO_PARTITION", "elsewhere")
	t.Setenv("SLURM_CONF", "/etc/slurm.conf")

	limits, _, err := (&slurmClient{sinfoCommand: fake}).getPartitions(context.Background())
	if err != nil || len(limits) != 1 {
		t.Fatalf("partitions = %+v, err = %v: a SINFO_ default must not reach sinfo", limits, err)
	}
	if !slices.Contains(slurmToolEnv("SINFO_", false), "SLURM_CONF=/etc/slurm.conf") {
		t.Error("sinfo must keep the other SLURM variables")
	}
}

func TestParseSinfoUnlimitedTime(t *testing.T) {
	limits, _ := parseSinfoPartitions("open|up|infinite|1-infinite|8|1000|(null)|2\nshort|up|1:00:00|1-infinite|8|1000|(null)|2\n")
	if len(limits) != 2 {
		t.Fatalf("got %d partitions, want 2", len(limits))
	}
	if !limits[0].TimeUnlimited || limits[0].MaxTime != 0 {
		t.Errorf("infinite = %+v, want TimeUnlimited with no MaxTime", limits[0])
	}
	if limits[1].TimeUnlimited || limits[1].MaxTime != time.Hour {
		t.Errorf("1:00:00 = %+v, want a one hour limit", limits[1])
	}
}

func TestParseSlurmTime(t *testing.T) {
	tests := map[string]time.Duration{
		"15:00":      15 * time.Minute,
		"30":         30 * time.Minute,
		"8:00:00":    8 * time.Hour,
		"1-00:00:00": 24 * time.Hour,
		"2-12":       60 * time.Hour,
		"2-12:30":    60*time.Hour + 30*time.Minute,
		"infinite":   0,
		"n/a":        0,
		"":           0,
	}
	for in, want := range tests {
		if got := parseSlurmTime(in); got != want {
			t.Errorf("parseSlurmTime(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestParseSlurmMaxNodes(t *testing.T) {
	tests := map[string]int{"1-infinite": 0, "1-4": 4, "4": 4, "infinite": 0, "": 0}
	for in, want := range tests {
		if got := parseSlurmMaxNodes(in); got != want {
			t.Errorf("parseSlurmMaxNodes(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestSlurmGresAndNodelistParsing(t *testing.T) {
	tests := []struct {
		name          string
		directives    []string
		wantUnparsed  bool
		wantGpuCount  int // 0: no GPU in the spec
		wantRemaining []string
	}{
		{name: "gres gpu with count", directives: []string{"--gres=gpu:2"}, wantGpuCount: 2},
		{name: "gres gpu without count", directives: []string{"--gres=gpu"}, wantGpuCount: 1},
		{name: "gres in the space form", directives: []string{"--gres gpu:a100:2"}, wantGpuCount: 2},
		{name: "gres that is not a GPU passes through", directives: []string{"--gres=lscratch:10"},
			wantRemaining: []string{"--gres=lscratch:10"}},
		{name: "gres that mixes a GPU with another resource", directives: []string{"--gres=lscratch:10,gpu:1"}, wantUnparsed: true},
		{name: "topology flag", directives: []string{"--ntasks-per-socket=2"}, wantUnparsed: true},
		{name: "short distribution", directives: []string{"-m cyclic"}, wantUnparsed: true},
		{name: "extra node info", directives: []string{"-B 2:4"}, wantUnparsed: true},
		{name: "hint", directives: []string{"--hint=nomultithread"}, wantUnparsed: true},
		{name: "mincpus", directives: []string{"--mincpus=8"}, wantUnparsed: true},
		{name: "overcommit", directives: []string{"--overcommit"}, wantUnparsed: true},
		{name: "short overcommit", directives: []string{"-O"}, wantUnparsed: true},
		{name: "node file", directives: []string{"--nodefile=nodes.txt"}, wantUnparsed: true},
		{name: "heterogeneous job", directives: []string{"-c 2", "hetjob", "-c 4"}, wantUnparsed: true},
		{name: "flag that changes no counts", directives: []string{"--constraint=gpu"}, wantRemaining: []string{"--constraint=gpu"}},
		{name: "nodelist of one node", directives: []string{"--nodelist=n01"}, wantRemaining: []string{"--nodelist=n01"}},
		{name: "short nodelist of one node", directives: []string{"-w n01"}, wantRemaining: []string{"-w n01"}},
		{name: "nodelist within --nodes", directives: []string{"-N 2", "--nodelist=n[01-02]"}, wantRemaining: []string{"--nodelist=n[01-02]"}},
		{name: "nodelist longer than --nodes", directives: []string{"-N 1", "--nodelist=n[01-02]"}, wantUnparsed: true},
		{name: "nodelist without --nodes", directives: []string{"--nodelist=n01,n02"}, wantUnparsed: true},
		{name: "nodelist that is a file", directives: []string{"--nodelist=/home/u/nodes.txt"}, wantUnparsed: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lines := []string{"#!/bin/bash", "#SBATCH -t 10"}
			for _, d := range tt.directives {
				lines = append(lines, "#SBATCH "+d)
			}
			path := filepath.Join(t.TempDir(), "test.sh")
			if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0644); err != nil {
				t.Fatal(err)
			}
			specs, err := readSpecs(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := model.IsUnparsed(specs); got != tt.wantUnparsed {
				t.Fatalf("IsUnparsed = %v; want %v", got, tt.wantUnparsed)
			}
			if tt.wantUnparsed {
				return
			}
			gpus := 0
			if specs.Spec.Gpu != nil {
				gpus = specs.Spec.Gpu.Count
			}
			if gpus != tt.wantGpuCount {
				t.Errorf("GPU count = %d; want %d", gpus, tt.wantGpuCount)
			}
			if !slices.Equal(specs.RemainingFlags, tt.wantRemaining) {
				t.Errorf("RemainingFlags = %q; want %q", specs.RemainingFlags, tt.wantRemaining)
			}
		})
	}
}

func TestSlurmSplitsItsDirectives(t *testing.T) {
	for in, want := range map[string][]string{
		"-c8":                           {"-c 8"},
		"-c\t8":                         {"-c 8"},
		"-c=8":                          {"-c=8"},
		"--mem   16G":                   {"--mem 16G"},
		"-p gpu --mem=16G -c 8":         {"-p gpu", "--mem=16G", "-c 8"},
		`--comment="a -c 8" -n2`:        {`--comment="a -c 8"`, "-n 2"},
		`--output=a\\ -b`:               {`--output=a\\`, "-b"},
		"--job-name=two words":          {"--job-name=two words"},
		"--nice -5":                     {"--nice -5"},
		"--requeue":                     {"--requeue"},
		"hetjob":                        {"hetjob"},
		"-H -c 4":                       {"-H", "-c 4"},
		"--wrap='x --mem=1G' --time=10": {"--wrap='x --mem=1G'", "--time=10"},
	} {
		if got := directive.Split(in, slurmAttached); !slices.Equal(got, want) {
			t.Errorf("splitDirective(%q) = %q, want %q", in, got, want)
		}
	}
}

// A cluster that does not answer says why.
func TestSlurmQueryFailureReportsTheToolsMessage(t *testing.T) {
	down := schedulertest.FakeTool(t, "echo 'the controller timed out' >&2; exit 1")
	if _, _, err := (&slurmClient{sinfoCommand: down}).getPartitions(context.Background()); err == nil || !strings.Contains(err.Error(), "the controller timed out") {
		t.Errorf("error = %v, want the tool's message", err)
	}
}

func TestMemVarHasTheFormOfTheRequest(t *testing.T) {
	for _, c := range []struct {
		rs   model.ResourceSpec
		want string
	}{
		{model.ResourceSpec{MemPerNodeMB: 100}, "SLURM_MEM_PER_NODE"},
		{model.ResourceSpec{MemPerCpuMB: 100}, "SLURM_MEM_PER_CPU"},
		{model.ResourceSpec{}, ""},
	} {
		if got := slurmMemVar(&c.rs); got != c.want {
			t.Errorf("%+v = %q, want %q", c.rs, got, c.want)
		}
	}
	settingstest.Override(t, "scheduler.slurm.emit_mem", "false")
	if got := slurmMemVar(&model.ResourceSpec{MemPerNodeMB: 100}); got != "" {
		t.Errorf("a script without its memory reads %q", got)
	}
}
