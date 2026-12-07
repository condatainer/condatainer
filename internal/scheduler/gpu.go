package scheduler

import "github.com/condatainer/condatainer/internal/scheduler/jobrequest"

// ParseGPU parses a GPU request, "N", "TYPE" or "TYPE:N", as a #GPU: header reads it.
func ParseGPU(s string) (*GpuSpec, error) {
	gpu, err := jobrequest.ParseGPU(s)
	if err != nil {
		return nil, err
	}
	return &GpuSpec{Type: gpu.Type, Count: gpu.Count}, nil
}
