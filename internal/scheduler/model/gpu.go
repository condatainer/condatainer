package model

import (
	"github.com/condatainer/condatainer/internal/scheduler/jobenv"
	"github.com/condatainer/condatainer/internal/scheduler/jobrequest"
)

// ParseGPU parses a GPU request, "N", "TYPE" or "TYPE:N", as a #GPU: header reads it.
func ParseGPU(s string) (*GpuSpec, error) {
	gpu, err := jobrequest.ParseGPU(s)
	if err != nil {
		return nil, err
	}
	return &GpuSpec{Type: gpu.Type, Count: gpu.Count}, nil
}

// CudaGpus is the GPUs CUDA_VISIBLE_DEVICES gives the job this process runs in, or nil when it names none.
func CudaGpus() *GpuSpec {
	if n := jobenv.CudaDevices(); n != nil && *n > 0 {
		return &GpuSpec{Count: *n}
	}
	return nil
}
