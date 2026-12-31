package model

import (
	"errors"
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

// The memory of a rank stays the same when the ranks or the CPUs change. Memory given per node is shared by more ranks.
func TestSetLayout(t *testing.T) {
	free := ResourceSpec{Ranks: 8, MemPerRankMB: 1000}
	onNodes := ResourceSpec{Ranks: 8, Nodes: 2, RanksPerNode: 4, MemPerNodeMB: 4000, Given: Layout{Nodes: true}}
	perNode := ResourceSpec{Nodes: 2, RanksPerNode: 4, Given: Layout{Nodes: true, RanksPerNode: true}}
	nodesOnly := ResourceSpec{Nodes: 2, Given: Layout{Nodes: true}}
	oneRank := ResourceSpec{Ranks: 1, Nodes: 1, RanksPerNode: 1}
	for _, tc := range []struct {
		name         string
		script       ResourceSpec
		ranks, nodes int
		want         [3]int // ranks, nodes, ranks per node
		err          error
	}{
		{"ranks on the same nodes", onNodes, 16, 0, [3]int{16, 2, 8}, nil},
		{"the same ranks on more nodes", onNodes, 0, 4, [3]int{8, 4, 2}, nil},
		{"uneven", onNodes, 7, 0, [3]int{7, 2, 4}, nil},
		{"more ranks, placed freely", free, 16, 0, [3]int{16, 0, 0}, nil},
		{"ranks that were free, on nodes", free, 0, 4, [3]int{8, 4, 2}, nil},
		{"ranks per node, only ranks", perNode, 16, 0, [3]int{}, ErrRanksPerNode},
		{"ranks per node, only nodes", perNode, 0, 4, [3]int{}, ErrRanksPerNode},
		{"ranks per node, both", perNode, 16, 4, [3]int{16, 4, 4}, nil},
		{"nodes only, ranks", nodesOnly, 16, 0, [3]int{16, 2, 8}, nil},
		{"nodes only, nodes", nodesOnly, 0, 4, [3]int{}, ErrRanksFromNodes},
		{"one rank, ranks", oneRank, 16, 0, [3]int{16, 0, 0}, nil},
		{"one rank, nodes", oneRank, 0, 4, [3]int{}, ErrTooManyNodes},
		{"back to one rank", free, 1, 0, [3]int{1, 1, 1}, nil},
		{"no flag", perNode, 0, 0, [3]int{0, 2, 4}, nil},
	} {
		rs := tc.script
		err := rs.SetLayout(tc.ranks, tc.nodes)
		if !errors.Is(err, tc.err) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.err)
			continue
		}
		if got := [3]int{rs.Ranks, rs.Nodes, rs.RanksPerNode}; err == nil && got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	free.CpusPerRank = 3
	if err := free.SetLayout(16, 0); err != nil || free.GetMemPerRankMB() != 1000 || free.CpuShareMB() != 334 {
		t.Errorf("a rank has %d MB, asked as %d for each CPU, want 1000 and 334", free.GetMemPerRankMB(), free.CpuShareMB())
	}
	if err := onNodes.SetLayout(16, 0); err != nil || onNodes.GetMemPerRankMB() != 500 {
		t.Errorf("16 ranks have %d MB each of 4000 for each of 2 nodes, want 500", onNodes.GetMemPerRankMB())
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
