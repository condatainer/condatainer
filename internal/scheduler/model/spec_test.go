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

// Memory is one value, per rank, per CPU or per node: whichever Override sets replaces the one that was there.
func TestOverrideMemoryReplacesTheOtherForm(t *testing.T) {
	for _, tc := range []struct {
		name  string
		base  ResourceSpec
		other ResourceSpec
		want  int64 // MB per rank
	}{
		{"per-node over per-CPU", ResourceSpec{CpusPerRank: 4, MemPerCpuMB: 1024}, ResourceSpec{MemPerNodeMB: 16384}, 16384},
		{"per-CPU over per-node", ResourceSpec{CpusPerRank: 4, MemPerNodeMB: 16384}, ResourceSpec{MemPerCpuMB: 1024}, 4096},
		{"per-node over per-node", ResourceSpec{CpusPerRank: 4, MemPerNodeMB: 2048}, ResourceSpec{MemPerNodeMB: 8192}, 8192},
		{"per-rank over per-node", ResourceSpec{RanksPerNode: 4, MemPerNodeMB: 2048}, ResourceSpec{MemPerRankMB: 1000}, 1000},
		{"no memory in other", ResourceSpec{CpusPerRank: 4, MemPerCpuMB: 1024}, ResourceSpec{CpusPerRank: 2}, 2048},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rs := tc.base
			rs.Override(&tc.other)
			if got := rs.GetMemPerRankMB(); got != tc.want {
				t.Errorf("memory per rank = %d MB, want %d", got, tc.want)
			}
		})
	}
}

func TestGpusPerNode(t *testing.T) {
	for _, tc := range []struct {
		name string
		rs   ResourceSpec
		per  GpuShare
		want int
		ok   bool
	}{
		{"per node", ResourceSpec{Ranks: 8}, GpuPerNode, 2, true},
		{"one rank", ResourceSpec{Ranks: 1}, GpuPerRank, 2, true},
		{"per rank, even", ResourceSpec{Ranks: 8, Nodes: 2, RanksPerNode: 4}, GpuPerRank, 8, true},
		{"per rank, uneven", ResourceSpec{Ranks: 9, Nodes: 3, RanksPerNode: 4}, GpuPerRank, 0, false},
		{"per rank, free", ResourceSpec{Ranks: 8}, GpuPerRank, 0, false},
		{"in all", ResourceSpec{Ranks: 8, Nodes: 2}, GpuPerJob, 1, true},
		{"in all, does not divide", ResourceSpec{Ranks: 9, Nodes: 3}, GpuPerJob, 0, false},
	} {
		tc.rs.Gpu = &GpuSpec{Count: 2, Per: tc.per}
		if n, ok := tc.rs.GpusPerNode(); ok != tc.ok || ok && n != tc.want {
			t.Errorf("%s: %d, %v, want %d, %v", tc.name, n, ok, tc.want, tc.ok)
		}
	}
}
