package htcondor

import (
	"context"
	"fmt"
	"os"
	"os/exec"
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
	"github.com/condatainer/condatainer/internal/testenv"
)

// An HTCondor submit file always sets getenv to True, once.
func TestHTCondorFullEnv(t *testing.T) {
	tests := []struct {
		name     string
		flags    []string
		wantNote bool
	}{
		{"no directive", []string{"request_disk = 1GB"}, false},
		{"limited", []string{"getenv = False", "request_disk = 1GB"}, true},
		{"already everything", []string{"getenv = true"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			notes := schedulertest.CaptureEnvNotes(t)
			got := htcondorFullEnv(tt.flags)
			var getenv []string
			for _, flag := range got {
				if strings.HasPrefix(strings.ToLower(flag), "getenv") {
					getenv = append(getenv, flag)
				}
			}
			if !slices.Equal(getenv, []string{"getenv = True"}) {
				t.Errorf("getenv lines = %q, want one set to True (all flags: %q)", getenv, got)
			}
			if got := len(*notes) > 0; got != tt.wantNote {
				t.Errorf("notes = %v, want one: %v", *notes, tt.wantNote)
			}
		})
	}
}

// newTestHTCondorClient creates an HTCondor scheduler instance for testing
// without requiring condor_submit to be installed
func newTestHTCondorClient() *htcondorClient {
	return &htcondorClient{
		condorSubmitBin: "/usr/bin/condor_submit", // fake path for testing
		condorQBin:      "/usr/bin/condor_q",      // fake path for testing
		condorStatusBin: "/usr/bin/condor_status", // fake path for testing
		jobIDRe:         regexp.MustCompile(`submitted to cluster (\d+)`),
	}
}

func TestHTCondorEmailParsing(t *testing.T) {
	tests := []struct {
		name         string
		scriptLines  []string
		wantBegin    bool
		wantEnd      bool
		wantFail     bool
		wantMailUser string
	}{
		{
			name: "Always notification",
			scriptLines: []string{
				"# HTCondor Submit File",
				"notification = Always",
				"notify_user = test@example.com",
				"queue",
			},
			wantBegin:    true,
			wantEnd:      true,
			wantFail:     true,
			wantMailUser: "test@example.com",
		},
		{
			name: "Complete notification",
			scriptLines: []string{
				"# HTCondor Submit File",
				"notification = Complete",
				"notify_user = user@domain.org",
				"queue",
			},
			wantBegin:    false,
			wantEnd:      true,
			wantFail:     false,
			wantMailUser: "user@domain.org",
		},
		{
			name: "Error notification",
			scriptLines: []string{
				"# HTCondor Submit File",
				"notification = Error",
				"queue",
			},
			wantBegin:    false,
			wantEnd:      false,
			wantFail:     true,
			wantMailUser: "",
		},
		{
			name: "Never notification",
			scriptLines: []string{
				"# HTCondor Submit File",
				"notification = Never",
				"queue",
			},
			wantBegin: false,
			wantEnd:   false,
			wantFail:  false,
		},
		{
			name: "Case insensitive notification",
			scriptLines: []string{
				"# HTCondor Submit File",
				"notification = always",
				"notify_user = Test@Example.COM",
				"queue",
			},
			wantBegin:    true,
			wantEnd:      true,
			wantFail:     true,
			wantMailUser: "Test@Example.COM",
		},
		{
			name: "No notification directives",
			scriptLines: []string{
				"# HTCondor Submit File",
				"request_cpus = 4",
				"queue",
			},
			wantBegin: false,
			wantEnd:   false,
			wantFail:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			scriptPath := filepath.Join(tmpDir, "test.sub")
			content := strings.Join(tt.scriptLines, "\n")
			if err := os.WriteFile(scriptPath, []byte(content), 0644); err != nil {
				t.Fatalf("Failed to create test submit file: %v", err)
			}

			specs, err := readSpecs(scriptPath)
			if err != nil {
				t.Fatalf("Failed to parse submit file: %v", err)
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

func TestHTCondorEmailScriptGeneration(t *testing.T) {
	tests := []struct {
		name             string
		emailOnBegin     bool
		emailOnEnd       bool
		emailOnFail      bool
		mailUser         string
		wantNotification string // expected notification value (empty = Never)
		wantNotifyUser   string
	}{
		{
			name:             "All three notifications (Always)",
			emailOnBegin:     true,
			emailOnEnd:       true,
			emailOnFail:      true,
			mailUser:         "test@example.com",
			wantNotification: "Always",
			wantNotifyUser:   "test@example.com",
		},
		{
			name:             "Only END (Complete)",
			emailOnBegin:     false,
			emailOnEnd:       true,
			emailOnFail:      false,
			mailUser:         "user@domain.org",
			wantNotification: "Complete",
			wantNotifyUser:   "user@domain.org",
		},
		{
			name:             "Only FAIL (Error)",
			emailOnBegin:     false,
			emailOnEnd:       false,
			emailOnFail:      true,
			mailUser:         "admin@company.com",
			wantNotification: "Error",
			wantNotifyUser:   "admin@company.com",
		},
		{
			name:             "No email notifications (Never)",
			emailOnBegin:     false,
			emailOnEnd:       false,
			emailOnFail:      false,
			wantNotification: "Never",
			wantNotifyUser:   "",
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
						Nodes:        1,
						RanksPerNode: 1,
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
					RemainingFlags: []string{},
				},
			}

			subPath, err := writeScript(jobSpec, tmpDir)
			if err != nil {
				t.Fatalf("Failed to create script: %v", err)
			}

			// Read the generated submit file
			content, err := os.ReadFile(subPath)
			if err != nil {
				t.Fatalf("Failed to read generated submit file: %v", err)
			}
			subContent := string(content)

			// Check notification directive
			expectedLine := "notification = " + tt.wantNotification
			if !strings.Contains(subContent, expectedLine) {
				t.Errorf("Submit file missing expected line: %q\nSubmit content:\n%s", expectedLine, subContent)
			}

			// Check notify_user directive
			if tt.wantNotifyUser != "" {
				expectedLine := "notify_user = " + tt.wantNotifyUser
				if !strings.Contains(subContent, expectedLine) {
					t.Errorf("Submit file missing expected line: %q\nSubmit content:\n%s", expectedLine, subContent)
				}
			} else {
				if strings.Contains(subContent, "notify_user =") {
					t.Errorf("Submit file should not contain notify_user directive\nSubmit content:\n%s", subContent)
				}
			}
		})
	}
}

func TestHTCondorEmailRoundTrip(t *testing.T) {
	tmpDir := t.TempDir()

	// Create a submit file with notification directives
	originalScript := `# HTCondor Submit File
universe = vanilla
executable = job.sh
request_cpus = 8
request_memory = 16384
+MaxRuntime = 7200
notification = Always
notify_user = roundtrip@example.com
queue
`
	scriptPath := filepath.Join(tmpDir, "original.sub")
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
	if specs.Spec.Time != 2*time.Hour {
		t.Errorf("Time = %v; want 2h", specs.Spec.Time)
	}

	// Generate a new submit file from parsed specs
	jobSpec := &model.JobSpec{
		Name:    "roundtrip_test",
		Command: "echo 'Running job'",
		Specs:   specs,
	}

	subPath, err := writeScript(jobSpec, tmpDir)
	if err != nil {
		t.Fatalf("Failed to create script: %v", err)
	}

	// Read the generated submit file
	content, err := os.ReadFile(subPath)
	if err != nil {
		t.Fatalf("Failed to read generated submit file: %v", err)
	}
	subContent := string(content)

	// Verify the generated submit file contains the notification directives
	if !strings.Contains(subContent, "notification = Always") {
		t.Errorf("Generated submit file missing notification directive:\n%s", subContent)
	}
	if !strings.Contains(subContent, "notify_user = roundtrip@example.com") {
		t.Errorf("Generated submit file missing notify_user directive:\n%s", subContent)
	}
	if !strings.Contains(subContent, "+MaxRuntime = 7200") {
		t.Errorf("Generated submit file missing +MaxRuntime directive:\n%s", subContent)
	}
	if !strings.Contains(subContent, "request_cpus = 8") {
		t.Errorf("Generated submit file missing request_cpus directive:\n%s", subContent)
	}
	if !strings.Contains(subContent, "request_memory = 16384") {
		t.Errorf("Generated submit file missing request_memory directive:\n%s", subContent)
	}

	// Verify NO duplicates
	notificationCount := strings.Count(subContent, "notification =")
	notifyUserCount := strings.Count(subContent, "notify_user =")
	maxRuntimeCount := strings.Count(subContent, "+MaxRuntime =")
	cpusCount := strings.Count(subContent, "request_cpus =")
	memCount := strings.Count(subContent, "request_memory =")
	if notificationCount != 1 {
		t.Errorf("Expected exactly 1 notification directive, found %d:\n%s", notificationCount, subContent)
	}
	if notifyUserCount != 1 {
		t.Errorf("Expected exactly 1 notify_user directive, found %d:\n%s", notifyUserCount, subContent)
	}
	if maxRuntimeCount != 1 {
		t.Errorf("Expected exactly 1 +MaxRuntime directive, found %d:\n%s", maxRuntimeCount, subContent)
	}
	if cpusCount != 1 {
		t.Errorf("Expected exactly 1 request_cpus directive, found %d:\n%s", cpusCount, subContent)
	}
	if memCount != 1 {
		t.Errorf("Expected exactly 1 request_memory directive, found %d:\n%s", memCount, subContent)
	}
}

func TestHTCondorCreateScriptUsesOutputDir(t *testing.T) {
	tmpOutputDir := t.TempDir()

	jobSpec := &model.JobSpec{
		Name:    "test/job",
		Command: "echo 'hello'",
		Specs: &model.ScriptSpecs{
			Spec: &model.ResourceSpec{
				Nodes:       1,
				CpusPerRank: 1,
			},
			RemainingFlags: []string{},
		},
	}

	subPath, err := writeScript(jobSpec, tmpOutputDir)
	if err != nil {
		t.Fatalf("writeScript failed: %v", err)
	}

	// Ensure the generated submit file uses outputDir for logs
	logPath := filepath.Join(tmpOutputDir, "test--job.log")
	content, err := os.ReadFile(subPath)
	if err != nil {
		t.Fatalf("Failed to read generated submit file: %v", err)
	}
	if !strings.Contains(string(content), fmt.Sprintf("output = %s", logPath)) {
		t.Errorf("Generated submit file does not contain expected output path %s\nSubmit:\n%s", logPath, string(content))
	}

	// Verify wrapper script was also created
	shPath := filepath.Join(tmpOutputDir, "test--job.sh")
	if _, err := os.Stat(shPath); os.IsNotExist(err) {
		t.Errorf("Wrapper script was not created at %s", shPath)
	}
}

func TestHTCondorResourceParsing(t *testing.T) {
	tests := []struct {
		name        string
		scriptLines []string
		wantCpus    int
		wantMemMB   int64
		wantGpus    int
		wantTime    time.Duration
	}{
		{
			name: "All resources",
			scriptLines: []string{
				"# HTCondor Submit File",
				"executable = job.sh",
				"request_cpus = 8",
				"request_memory = 16384",
				"request_gpus = 2",
				"+MaxRuntime = 3600",
				"queue",
			},
			wantCpus:  8,
			wantMemMB: 16384,
			wantGpus:  2,
			wantTime:  time.Hour,
		},
		{
			name: "Memory with GB suffix",
			scriptLines: []string{
				"# HTCondor Submit File",
				"request_cpus = 4",
				"request_memory = 8GB",
				"queue",
			},
			wantCpus:  4,
			wantMemMB: 8192,
			wantGpus:  0,
			wantTime:  2 * time.Hour, // default
		},
		{
			name: "Memory with MB suffix",
			scriptLines: []string{
				"# HTCondor Submit File",
				"request_memory = 4096MB",
				"queue",
			},
			wantCpus:  1, // default
			wantMemMB: 4096,
			wantGpus:  0,
			wantTime:  2 * time.Hour, // default
		},
		{
			name: "Plain memory (default MB)",
			scriptLines: []string{
				"# HTCondor Submit File",
				"request_memory = 2048",
				"queue",
			},
			wantCpus:  1, // default
			wantMemMB: 2048,
			wantGpus:  0,
			wantTime:  2 * time.Hour, // default
		},
		{
			name: "Only CPUs",
			scriptLines: []string{
				"# HTCondor Submit File",
				"request_cpus = 16",
				"queue",
			},
			wantCpus:  16,
			wantMemMB: 2048, // default
			wantGpus:  0,
			wantTime:  2 * time.Hour, // default
		},
		{
			name: "Only GPUs",
			scriptLines: []string{
				"# HTCondor Submit File",
				"request_gpus = 4",
				"queue",
			},
			wantCpus:  1,    // default
			wantMemMB: 2048, // default
			wantGpus:  4,
			wantTime:  2 * time.Hour, // default
		},
		{
			name: "Time in seconds",
			scriptLines: []string{
				"# HTCondor Submit File",
				"+MaxRuntime = 86400",
				"queue",
			},
			wantCpus:  1,    // default
			wantMemMB: 2048, // default
			wantGpus:  0,
			wantTime:  24 * time.Hour,
		},
		{
			name: "No resource directives (defaults)",
			scriptLines: []string{
				"# HTCondor Submit File",
				"# Just a comment",
			},
			wantCpus:  1,    // default
			wantMemMB: 2048, // default
			wantGpus:  0,
			wantTime:  2 * time.Hour, // default
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			scriptPath := filepath.Join(tmpDir, "test.sub")
			content := strings.Join(tt.scriptLines, "\n")
			if err := os.WriteFile(scriptPath, []byte(content), 0644); err != nil {
				t.Fatalf("Failed to create test submit file: %v", err)
			}

			specs, err := readSpecs(scriptPath)
			if err != nil {
				t.Fatalf("Failed to parse submit file: %v", err)
			}

			if specs.Spec.CpusPerRank != tt.wantCpus {
				t.Errorf("Ncpus = %d; want %d", specs.Spec.CpusPerRank, tt.wantCpus)
			}
			if specs.Spec.MemPerNodeMB != tt.wantMemMB {
				t.Errorf("MemMB = %d; want %d", specs.Spec.MemPerNodeMB, tt.wantMemMB)
			}
			if tt.wantGpus > 0 {
				if specs.Spec.Gpu == nil {
					t.Errorf("Gpu is nil; want count %d", tt.wantGpus)
				} else if specs.Spec.Gpu.Count != tt.wantGpus {
					t.Errorf("Gpu.Count = %d; want %d", specs.Spec.Gpu.Count, tt.wantGpus)
				}
			} else {
				if specs.Spec.Gpu != nil {
					t.Errorf("Gpu = %+v; want nil", specs.Spec.Gpu)
				}
			}
			if specs.Spec.Time != tt.wantTime {
				t.Errorf("Time = %v; want %v", specs.Spec.Time, tt.wantTime)
			}
		})
	}
}

func TestHTCondorJobResources(t *testing.T) {
	ad := func(t *testing.T, lines string) {
		t.Helper()
		path := filepath.Join(t.TempDir(), ".job.ad")
		if err := os.WriteFile(path, []byte(lines), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("_CONDOR_JOB_AD", path)
	}

	t.Run("not in job", func(t *testing.T) {
		testenv.ClearJobEnvFor(t)
		if res := Kind.Resources(); res != nil {
			t.Fatalf("expected nil, got %+v", res)
		}
	})

	t.Run("what the slot gave", func(t *testing.T) {
		testenv.ClearJobEnvFor(t)
		ad(t, "RequestCpus = 2\nRequestMemory = 1500\nCpusProvisioned = 2\nMemoryProvisioned = 1536\nGpusProvisioned = 2\nRequestGPUs = 2\n")
		t.Setenv("CUDA_VISIBLE_DEVICES", "GPU-a,GPU-b")
		res := Kind.Resources()
		if res == nil || res.CpusPerRank != 2 || res.MemPerNodeMB != 1536 || res.Gpu == nil || res.Gpu.Count != 2 {
			t.Errorf("res = %+v", res)
		}
	})

	t.Run("the request without provisioned values", func(t *testing.T) {
		testenv.ClearJobEnvFor(t)
		ad(t, "RequestCpus = 4\nRequestMemory = 8192\n")
		res := Kind.Resources()
		if res == nil || res.CpusPerRank != 4 || res.MemPerNodeMB != 8192 || res.Gpu != nil {
			t.Errorf("res = %+v", res)
		}
	})

	t.Run("a memory expression is not a size", func(t *testing.T) {
		testenv.ClearJobEnvFor(t)
		ad(t, "RequestCpus = 1\nRequestMemory = ifthenelse(MemoryUsage =!= undefined,MemoryUsage,128)\n")
		if res := Kind.Resources(); res == nil || res.CpusPerRank != 1 || res.MemPerNodeMB != 0 {
			t.Errorf("res = %+v", res)
		}
	})

	t.Run("no GPU though CUDA_VISIBLE_DEVICES hides them", func(t *testing.T) {
		testenv.ClearJobEnvFor(t)
		ad(t, "CpusProvisioned = 1\nMemoryProvisioned = 128\nGpusProvisioned = 0\n")
		t.Setenv("CUDA_VISIBLE_DEVICES", "10000")
		if res := Kind.Resources(); res == nil || res.Gpu != nil {
			t.Errorf("res = %+v", res)
		}
	})
}

func TestHTCondorSubmitFileFormat(t *testing.T) {
	tmpDir := t.TempDir()

	jobSpec := &model.JobSpec{
		Name:    "format_test",
		Command: "echo 'hello world'",
		Specs: &model.ScriptSpecs{
			Spec: &model.ResourceSpec{
				Nodes:        1,
				RanksPerNode: 1,
				CpusPerRank:  8,
				MemPerNodeMB: 16384,
				Time:         2 * time.Hour,
				Gpu:          &model.GpuSpec{Type: "gpu", Count: 2},
			},
			Control: model.RuntimeConfig{
				JobName: "format_test",
			},
			RemainingFlags: []string{},
		},
	}

	subPath, err := writeScript(jobSpec, tmpDir)
	if err != nil {
		t.Fatalf("Failed to create script: %v", err)
	}

	content, err := os.ReadFile(subPath)
	if err != nil {
		t.Fatalf("Failed to read submit file: %v", err)
	}
	subContent := string(content)

	// Verify submit file structure
	requiredLines := []string{
		"universe = vanilla",
		"executable =",
		"transfer_executable = false",
		"request_cpus = 8",
		"request_memory = 16384",
		"request_gpus = 2",
		"+MaxRuntime = 7200",
		"periodic_remove = (JobStatus == 5 && HoldReasonCode == 34) || (JobStatus == 2 && time() - JobCurrentStartDate > 7200)",
		"notification = Never",
		"queue",
	}

	for _, line := range requiredLines {
		if !strings.Contains(subContent, line) {
			t.Errorf("Submit file missing required line: %q\nContent:\n%s", line, subContent)
		}
	}

	// Verify the wrapper script exists and is executable
	shPath := filepath.Join(tmpDir, "format_test.sh")
	info, err := os.Stat(shPath)
	if err != nil {
		t.Fatalf("Wrapper script not found: %v", err)
	}
	if info.Mode()&0111 == 0 {
		t.Errorf("Wrapper script is not executable: mode %v", info.Mode())
	}

	// Read wrapper script and verify it contains the command
	shContent, err := os.ReadFile(shPath)
	if err != nil {
		t.Fatalf("Failed to read wrapper script: %v", err)
	}
	if !strings.Contains(string(shContent), "echo 'hello world'") {
		t.Errorf("Wrapper script missing command:\n%s", string(shContent))
	}
	if !strings.Contains(string(shContent), "#!/bin/bash") {
		t.Errorf("Wrapper script missing shebang:\n%s", string(shContent))
	}
}

func TestHTCondorMemoryParsing(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantMB  int64
		wantErr bool
	}{
		{"Plain number (default MB)", "4096", 4096, false},
		{"MB suffix", "8192MB", 8192, false},
		{"GB suffix", "16GB", 16384, false},
		{"G suffix", "8G", 8192, false},
		{"KB suffix", "1048576KB", 1024, false},
		{"TB suffix", "1TB", 1048576, false},
		{"Empty string", "", 0, true},
		{"A fraction", "1.5GB", 1536, false},
		{"Rounded up", "0.3 g", 308, false},
		{"KB rounded up", "1500K", 2, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseHTCondorMemory(tt.input)
			if (err != nil) != tt.wantErr {
				t.Errorf("parseHTCondorMemory(%q) error = %v, wantErr %v", tt.input, err, tt.wantErr)
				return
			}
			if !tt.wantErr && got != tt.wantMB {
				t.Errorf("parseHTCondorMemory(%q) = %d; want %d", tt.input, got, tt.wantMB)
			}
		})
	}
}

func TestHTCondorTimeParsing(t *testing.T) {
	tests := []struct {
		name     string
		line     string
		wantTime time.Duration
	}{
		{"1 hour", "+MaxRuntime = 3600", time.Hour},
		{"24 hours", "+MaxRuntime = 86400", 24 * time.Hour},
		{"1 second", "+MaxRuntime = 1", time.Second},
		{"HTCondor's own limit", "allowed_execute_duration = 1800", 30 * time.Minute},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			scriptPath := filepath.Join(tmpDir, "test.sub")
			content := fmt.Sprintf("# HTCondor Submit File\n%s\nqueue\n", tt.line)
			if err := os.WriteFile(scriptPath, []byte(content), 0644); err != nil {
				t.Fatalf("Failed to create test submit file: %v", err)
			}

			specs, err := readSpecs(scriptPath)
			if err != nil {
				t.Fatalf("Failed to parse submit file: %v", err)
			}
			if specs.Spec.Time != tt.wantTime {
				t.Errorf("Time = %v; want %v", specs.Spec.Time, tt.wantTime)
			}
		})
	}
}

func TestHTCondorDefaultNodesTasks(t *testing.T) {
	tests := []struct {
		name  string
		lines []string
	}{
		{
			name: "with resources",
			lines: []string{
				"# HTCondor Submit File",
				"request_cpus = 8",
				"request_memory = 16384",
				"queue",
			},
		},
		{
			name: "no directives",
			lines: []string{
				"# Empty submit file",
			},
		},
		{
			name: "full job",
			lines: []string{
				"# HTCondor Submit File",
				"executable = job.sh",
				"request_cpus = 16",
				"request_memory = 32768",
				"request_gpus = 2",
				"+MaxRuntime = 3600",
				"queue",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			scriptPath := filepath.Join(tmpDir, "test.sub")
			content := strings.Join(tt.lines, "\n")
			if err := os.WriteFile(scriptPath, []byte(content), 0644); err != nil {
				t.Fatalf("Failed to create test submit file: %v", err)
			}

			specs, err := readSpecs(scriptPath)
			if err != nil {
				t.Fatalf("Failed to parse submit file: %v", err)
			}

			// HTCondor is inherently single-node, so Nodes and Ranks should always be 1
			if specs.Spec.Nodes != 1 {
				t.Errorf("Nodes = %d; want 1", specs.Spec.Nodes)
			}
			if specs.Spec.RanksPerNode != 1 {
				t.Errorf("Ranks = %d; want 1", specs.Spec.RanksPerNode)
			}
		})
	}
}

func TestHTCondorReadsAScript(t *testing.T) {
	tmpDir := t.TempDir()

	script := `# HTCondor Submit File
universe = vanilla
executable = job.sh
request_cpus = 4
request_memory = 8192
request_gpus = 1
+MaxRuntime = 7200
notification = Complete
notify_user = user@example.com
queue
`
	scriptPath := filepath.Join(tmpDir, "test.sub")
	if err := os.WriteFile(scriptPath, []byte(script), 0644); err != nil {
		t.Fatalf("Failed to create test submit file: %v", err)
	}

	specs, err := readSpecs(scriptPath)
	if err != nil {
		t.Fatalf("readSpecs failed: %v", err)
	}

	if specs.ScriptPath != directive.AbsPath("job.sh") {
		t.Errorf("ScriptPath = %q; want %q", specs.ScriptPath, directive.AbsPath("job.sh"))
	}
	if specs.Spec.CpusPerRank != 4 {
		t.Errorf("Ncpus = %d; want 4", specs.Spec.CpusPerRank)
	}
	if specs.Spec.MemPerNodeMB != 8192 {
		t.Errorf("MemMB = %d; want 8192", specs.Spec.MemPerNodeMB)
	}
	if specs.Spec.Gpu == nil || specs.Spec.Gpu.Count != 1 {
		t.Errorf("Gpu = %+v; want count 1", specs.Spec.Gpu)
	}
	if specs.Spec.Time != 2*time.Hour {
		t.Errorf("Time = %v; want 2h", specs.Spec.Time)
	}
	if !specs.Control.EmailOnEnd {
		t.Error("EmailOnEnd should be true for Complete notification")
	}
	if specs.Control.MailUser != "user@example.com" {
		t.Errorf("MailUser = %q; want %q", specs.Control.MailUser, "user@example.com")
	}
	// RemainingFlags should be empty - all flags above are recognized and parsed into typed fields
	if len(specs.RemainingFlags) != 0 {
		t.Errorf("RemainingFlags count = %d; want 0 (all flags were recognized)", len(specs.RemainingFlags))
	}
}

// What a submit file says beyond the job's size reaches the job, and what describes the user's own executable does not.
func TestHTCondorKeepsTheLinesOfASubmitFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "job.sub")
	text := `universe = vanilla
executable = job.sh
arguments = a b
log = mine.log
request_cpus = 2
+RequestRuntime = 86400
+JobDurationCategory = "Long"
requirements = HasFast && \
  Machine != "bad"
periodic_remove = NumJobStarts > 3
if version >= 8.0
  concurrency_limits = licence
endif
queue 5
request_cpus = 9
`
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	specs, err := readSpecs(path)
	if err != nil {
		t.Fatal(err)
	}
	if specs.Spec.CpusPerRank != 2 {
		t.Errorf("CPUs = %d, want the 2 before the queue statement", specs.Spec.CpusPerRank)
	}
	specs.Control.ExcludeNodes = []string{"node7"}
	specs.Spec.Time = time.Hour
	out := "\n" + string(htcondorSubmitFile(&model.JobSpec{Specs: specs}, "/logs/job_1.sh"))
	for _, want := range []string{
		`+RequestRuntime = 86400`, `+JobDurationCategory = "Long"`,
		`requirements = (HasFast && Machine != "bad") && (Machine != "node7")`,
		`periodic_remove = (JobStatus == 5 && HoldReasonCode == 34) || (JobStatus == 2 && time() - JobCurrentStartDate > 3600) || (NumJobStarts > 3)`,
		"if version >= 8.0\nconcurrency_limits = licence\nendif", "executable = /logs/job_1.sh", "queue",
	} {
		if strings.Count(out, "\n"+want+"\n") != 1 {
			t.Errorf("want %q once in\n%s", want, out)
		}
	}
	for _, not := range []string{"arguments", "mine.log", "queue 5", "= job.sh"} {
		if strings.Contains(out, not) {
			t.Errorf("%q is in\n%s", not, out)
		}
	}
}

// A job on several machines is left unparsed, so it never runs as one rank.
func TestHTCondorParallelUniverseIsUnparsed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "job.sub")
	text := "Universe = Parallel\nexecutable = job.sh\nmachine_count = 4\nrequest_cpus = 2\nqueue\n"
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	specs, err := readSpecs(path)
	if err != nil {
		t.Fatal(err)
	}
	if !model.IsUnparsed(specs) || !strings.Contains(fmt.Sprint(specs.SpecErr), "Universe = Parallel") {
		t.Errorf("spec = %+v, reason = %v; want unparsed, with the line named", specs.Spec, specs.SpecErr)
	}
}

// A site's own time line is not read, so the file gets no limit here. On another scheduler that line is lost, and the default applies.
func TestHTCondorNoTimeHasNoLimit(t *testing.T) {
	lines := []string{"executable = job.sh", "request_cpus = 1", `+JobDurationCategory = "Long"`, "queue"}
	specs, err := parseHTCondor("job.sub", lines, model.Host{Bin: "/usr/bin/condor_submit"})
	if err != nil {
		t.Fatal(err)
	}
	out := string(htcondorSubmitFile(&model.JobSpec{Specs: specs}, "/logs/job.sh"))
	if strings.Contains(out, "MaxRuntime") || strings.Contains(out, "JobCurrentStartDate") || !strings.Contains(out, lines[2]) {
		t.Errorf("want the site's line and no time limit in\n%s", out)
	}
	if specs, err = parseHTCondor("job.sub", lines, model.Host{}); err != nil || specs.Spec.Time != model.GetSpecDefaults().Time {
		t.Errorf("elsewhere the time = %v, %v; want the default", specs.Spec.Time, err)
	}
}

// A submit file asks for a job, also when it names only its script.
func TestHTCondorSubmitFileWithoutResources(t *testing.T) {
	specs, err := parseHTCondor("job.sub", []string{"executable = /data/job.sh", "queue"}, model.Host{Bin: "/usr/bin/condor_submit"})
	if err != nil {
		t.Fatal(err)
	}
	if !model.HasSchedulerSpecs(specs) || specs.ScriptPath != "/data/job.sh" || specs.Spec == nil || specs.Spec.CpusPerRank != model.GetSpecDefaults().CpusPerRank {
		t.Errorf("specs = %+v, want a job of the script with the default resources", specs)
	}
}

// An account and a GPU type have no line in a submit file, and the user is told.
func TestHTCondorIgnored(t *testing.T) {
	specs := &model.ScriptSpecs{Control: model.RuntimeConfig{Account: "lab"}, Spec: &model.ResourceSpec{Gpu: &model.GpuSpec{Type: "a100", Count: 2}}}
	if got := strings.Join(htcondorIgnored(specs), "\n"); !strings.Contains(got, `"lab"`) || !strings.Contains(got, `"a100"`) {
		t.Errorf("ignored = %q, want the account and the GPU type", got)
	}
	plain := &model.ScriptSpecs{Spec: &model.ResourceSpec{Gpu: &model.GpuSpec{Type: "gpu", Count: 2}}}
	if got := htcondorIgnored(plain); len(got) != 0 {
		t.Errorf("ignored = %q, want none for a number of GPUs", got)
	}
}

// The job script names its own node, whatever HOSTNAME the submitting shell passed on.
func TestHTCondorJobNamesItsNode(t *testing.T) {
	path, err := writeScript(&model.JobSpec{Name: "job", Command: "true", Specs: &model.ScriptSpecs{Spec: &model.ResourceSpec{CpusPerRank: 1}}}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", strings.TrimSuffix(path, ".sub")+".sh")
	cmd.Env = append(os.Environ(), "HOSTNAME=submit-host")
	out, _ := cmd.CombinedOutput()
	if node, _ := os.Hostname(); !strings.Contains(string(out), "Node:       "+node+"\n") {
		t.Errorf("want the node %q in\n%s", node, out)
	}
}

// A dependency is refused before condor_submit runs; without one the job is submitted.
func TestHTCondorSubmitRefusesDependencies(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "called")
	bin := filepath.Join(dir, "condor_submit")
	script := fmt.Sprintf("#!/bin/sh\necho called >> %s\necho '1 job(s) submitted to cluster 7.'\n", marker)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	sched := &htcondorClient{condorSubmitBin: bin, jobIDRe: regexp.MustCompile(`submitted to cluster (\d+)`)}

	deps := []model.Dependency{{Type: model.DependencyAfterOK, JobIDs: []string{"5"}}}
	if _, err := sched.Submit(t.Context(), "job.sub", deps); err == nil {
		t.Fatal("Submit with a dependency succeeded")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("condor_submit ran for a job with a dependency")
	}
	if id, err := sched.Submit(t.Context(), "job.sub", nil); err != nil || id.String() != "7" {
		t.Fatalf("Submit without dependencies = %q, %v; want 7", id, err)
	}
}

// A job ad as HTCondor writes it: one "Attribute = value" per line.
func writeJobAd(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), ".job.ad")
	ad := "Cmd = \"/tmp/job.sh\"\nClusterId = 42\nProcId = 3\nRequestCpus = 4\n"
	if err := os.WriteFile(path, []byte(ad), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestHTCondorCurrentJobID(t *testing.T) {
	k := Kind

	t.Run("outside a job", func(t *testing.T) {
		t.Setenv("_CONDOR_JOB_AD", "")
		if got := k.JobID(); got != "" {
			t.Errorf("JobID = %q; want empty", got)
		}
	})

	// Submit returns the cluster ID, so that is the ID a running job compares against.
	t.Run("cluster ID from the job ad", func(t *testing.T) {
		t.Setenv("_CONDOR_JOB_AD", writeJobAd(t))
		if got := k.JobID(); got != "42" {
			t.Errorf("JobID = %q; want 42", got)
		}
	})

	// The lock of a build in a DAG has the ID of the DAG.
	t.Run("ID of its DAG", func(t *testing.T) {
		path := writeJobAd(t)
		ad, _ := os.ReadFile(path)
		if err := os.WriteFile(path, append(ad, "CntDagJob = 41\nDAGManJobId = 41\n"...), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("_CONDOR_JOB_AD", path)
		if got := k.JobID(); got != "41" {
			t.Errorf("JobID = %q; want 41", got)
		}
	})

	t.Run("attribute missing", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), ".job.ad")
		if err := os.WriteFile(path, []byte("RequestCpus = 4\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("_CONDOR_JOB_AD", path)
		if got := k.JobID(); got != "" {
			t.Errorf("JobID = %q; want empty", got)
		}
	})
}

// The expressions the wrapper script runs give the IDs HTCondor wrote in the job ad.
func TestHTCondorJobIDExpressions(t *testing.T) {
	t.Setenv("_CONDOR_JOB_AD", writeJobAd(t))
	for _, tt := range []struct{ name, expr, want string }{
		{"cluster", Kind.JobIDExpr, "42"},
		{"label", jobAdLabelExpr, "42.3"},
		{"process", jobAdExpr("ProcId"), "3"},
	} {
		out, err := exec.Command("bash", "-c", `echo "`+tt.expr+`"`).Output()
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if got := strings.TrimSpace(string(out)); got != tt.want {
			t.Errorf("%s expression = %q; want %q", tt.name, got, tt.want)
		}
	}
}

// HTCondor sets no job ID variable, so the wrapper never refers to one.
func TestHTCondorWrapperJobID(t *testing.T) {
	dir := t.TempDir()
	jobSpec := &model.JobSpec{
		Name:    "idtest",
		Command: "echo hi",
		Specs:   &model.ScriptSpecs{Spec: &model.ResourceSpec{CpusPerRank: 1}, RemainingFlags: []string{}},
		Array:   &model.ArraySpec{InputFile: "args.txt", Count: 2},
	}
	if _, err := writeScript(jobSpec, dir); err != nil {
		t.Fatalf("writeScript: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(dir, "idtest.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "_CONDOR_CLUSTER_ID") || strings.Contains(string(body), "_CONDOR_PROC_ID") {
		t.Errorf("wrapper refers to an unset variable\n%s", body)
	}
	if !strings.Contains(string(body), "ClusterId") || !strings.Contains(string(body), "ProcId") {
		t.Errorf("wrapper does not read the job ad\n%s", body)
	}
}

// An array task's log is named by the wrapper from its ProcId, the same as the other schedulers.
func TestHTCondorArrayLogInWrapper(t *testing.T) {
	dir := t.TempDir()
	jobSpec := &model.JobSpec{
		Name:    "arr",
		Command: "echo hi",
		Specs:   &model.ScriptSpecs{Spec: &model.ResourceSpec{CpusPerRank: 1}, RemainingFlags: []string{}},
		Array:   &model.ArraySpec{InputFile: "/in/args.txt", Count: 3},
	}
	if _, err := writeScript(jobSpec, dir); err != nil {
		t.Fatalf("writeScript: %v", err)
	}
	sh, err := os.ReadFile(filepath.Join(dir, "arr.sh"))
	if err != nil {
		t.Fatal(err)
	}
	sub, err := os.ReadFile(filepath.Join(dir, "arr.sub"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ProcId", "+ 1))", `sed -n "${_ARRAY_IDX}p" /in/args.txt`, "cut -c1-40", "exec &>"} {
		if !strings.Contains(string(sh), want) {
			t.Errorf("wrapper missing %q\n%s", want, sh)
		}
	}
	for _, want := range []string{"output = /dev/null", "queue 3"} {
		if !strings.Contains(string(sub), want) {
			t.Errorf("submit file missing %q\n%s", want, sub)
		}
	}
	if strings.Contains(string(sub), "array_args") {
		t.Errorf("submit file still names logs from array_args\n%s", sub)
	}
}

func TestHTCondorJobIDs(t *testing.T) {
	schedulertest.CheckJobIDs(t, Kind, "160", "160.2", "160.10", "", "abc", "160.", "160_2", "160.1.2")
}

func TestHTCondorPoolIsOneDefaultPartition(t *testing.T) {
	pool := parseHTCondorPool("24 31877 1 gpuhost\n24 31000 undefined cpuhost1\n24 31500 undefined cpuhost2\n")
	if pool.machines != 3 || pool.maxCpus != 24 || pool.maxMemMB != 31877 {
		t.Fatalf("pool = %+v", pool)
	}
	if len(pool.gpus) != 1 || pool.gpus[0].Total != 1 || pool.gpus[0].Partition != "default" {
		t.Errorf("gpus = %+v", pool.gpus)
	}
	h := newTestHTCondorClient()
	limits := h.getClusterLimits(context.Background(), pool)
	if len(limits) != 1 {
		t.Fatalf("limits = %+v", limits)
	}
	if limits[0].Partition != "default" || limits[0].Nodes != 3 || limits[0].MaxGpus != 1 {
		t.Errorf("limit = %+v", limits[0])
	}
	nodes, gpus := 0, 0
	for _, n := range limits[0].NodeTypes {
		nodes += n.Nodes
		for _, g := range n.Gpus {
			gpus += g.PerNode
		}
	}
	if nodes != 3 || gpus != 1 {
		t.Errorf("node types = %+v", limits[0].NodeTypes)
	}
}

func TestHTCondorFixedSlotsOfAMachineAddUp(t *testing.T) {
	pool := parseHTCondorPool("4 4096 1 cut\n4 4096 1 cut\n4 4096 0 cut\n24 31877 undefined whole\n")
	want := []model.NodeType{
		{Nodes: 1, Cpus: 12, MemMB: 12288, Gpus: []model.NodeGpu{{Type: "gpu", PerNode: 2}}},
		{Nodes: 1, Cpus: 24, MemMB: 31877},
	}
	if pool.machines != 2 || !reflect.DeepEqual(pool.nodeTypes, want) {
		t.Errorf("machines = %d, node types = %+v; want %+v", pool.machines, pool.nodeTypes, want)
	}
}

// A spec that gives memory per CPU asks HTCondor for the whole task's memory, and exports it.
func TestHTCondorRequestsTheMemoryOfTheTask(t *testing.T) {
	dir := t.TempDir()
	jobSpec := &model.JobSpec{
		Name:    "permem",
		Command: "true",
		Specs:   &model.ScriptSpecs{Spec: &model.ResourceSpec{Nodes: 1, CpusPerRank: 4, MemPerCpuMB: 1024}},
	}
	subPath, err := writeScript(jobSpec, dir)
	if err != nil {
		t.Fatal(err)
	}
	sub, _ := os.ReadFile(subPath)
	if !strings.Contains(string(sub), "request_memory = 4096MB\n") {
		t.Errorf("submit file:\n%s", sub)
	}
	sh, _ := os.ReadFile(filepath.Join(dir, "permem.sh"))
	if !strings.Contains(string(sh), "export MEM=4096\n") {
		t.Errorf("job script:\n%s", sh)
	}
}

func TestHTCondorVersion(t *testing.T) {
	for name, tc := range map[string]struct{ script, want string }{
		"the version":     {"#!/bin/sh\necho '$CondorVersion: 26.0.3 2026-12-16 BuildID: 991011 $'\necho '$CondorPlatform: x86_64_AlmaLinux9 $'\n", "26.0.3"},
		"another answer":  {"#!/bin/sh\necho hello\n", ""},
		"a failure":       {"#!/bin/sh\nexit 1\n", ""},
		"no such command": {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.script != "" {
				if err := os.WriteFile(filepath.Join(dir, "condor_version"), []byte(tc.script), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if got := newHTCondorClient(filepath.Join(dir, "condor_submit")).Version(t.Context()); got != tc.want {
				t.Errorf("Version = %q, want %q", got, tc.want)
			}
		})
	}
}

// A pool that does not answer says why, and is asked again the next time.
func TestHTCondorQueryFailureIsNotRemembered(t *testing.T) {
	down := schedulertest.FakeTool(t, "echo 'the controller timed out' >&2; exit 1")
	condor := &htcondorClient{condorStatusBin: down}
	if _, err := condor.ClusterInfo(context.Background()); err == nil || !strings.Contains(err.Error(), "the controller timed out") {
		t.Errorf("error = %v, want the tool's message", err)
	}
	condor.condorStatusBin = schedulertest.FakeTool(t, "echo 8 16000 undefined node1")
	if info, err := condor.ClusterInfo(context.Background()); err != nil || info.MaxCpusPerNode != 8 {
		t.Errorf("after the pool came back: %+v, %v", info, err)
	}
}

func TestHTCondorToolFailureIsNoAnswer(t *testing.T) {
	schedulertest.CheckNoAnswer(t, Kind, "condor_q", "condor_rm")
}
