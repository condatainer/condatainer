package model

import (
	"testing"
	"time"
)

func TestSpecDefaultsInitialValues(t *testing.T) {
	defaults := GetSpecDefaults()
	if defaults.CpusPerRank != 1 {
		t.Errorf("CpusPerRank = %d; want 1", defaults.CpusPerRank)
	}
	if defaults.Nodes != 0 {
		t.Errorf("Nodes = %d; want 0", defaults.Nodes)
	}
	if defaults.RanksPerNode != 0 {
		t.Errorf("RanksPerNode = %d; want 0", defaults.RanksPerNode)
	}
	if defaults.MemPerNodeMB != 2048 {
		t.Errorf("MemPerNodeMB = %d; want 2048", defaults.MemPerNodeMB)
	}
	if defaults.Time != 2*time.Hour {
		t.Errorf("Time = %v; want 2h", defaults.Time)
	}
}

// Memory is one value, per CPU or per node: whichever Override sets replaces the one that was there.
func TestOverrideMemoryReplacesTheOtherForm(t *testing.T) {
	for _, tc := range []struct {
		name  string
		base  ResourceSpec
		other ResourceSpec
		want  int64 // MB per task
	}{
		{"per-node over per-CPU", ResourceSpec{CpusPerRank: 4, MemPerCpuMB: 1024}, ResourceSpec{MemPerNodeMB: 16384}, 16384},
		{"per-CPU over per-node", ResourceSpec{CpusPerRank: 4, MemPerNodeMB: 16384}, ResourceSpec{MemPerCpuMB: 1024}, 4096},
		{"per-node over per-node", ResourceSpec{CpusPerRank: 4, MemPerNodeMB: 2048}, ResourceSpec{MemPerNodeMB: 8192}, 8192},
		{"no memory in other", ResourceSpec{CpusPerRank: 4, MemPerCpuMB: 1024}, ResourceSpec{CpusPerRank: 2}, 2048},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rs := tc.base
			rs.Override(&tc.other)
			if got := rs.GetMemPerRankMB(); got != tc.want {
				t.Errorf("memory per task = %d MB, want %d", got, tc.want)
			}
		})
	}
}
