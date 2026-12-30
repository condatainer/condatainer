package scheduler

import (
	"os"
	"strings"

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

// cudaGpus is the GPUs CUDA_VISIBLE_DEVICES gives the job this process runs in, or nil when it names none.
func cudaGpus() *GpuSpec {
	if n := getCudaDeviceCount(); n != nil && *n > 0 {
		return &GpuSpec{Count: *n}
	}
	return nil
}

// getCudaDeviceCount is the number of devices CUDA_VISIBLE_DEVICES names, or nil if it is unset or empty.
// A negative index or "NoDevFiles" names no device and ends the list, as CUDA reads it.
func getCudaDeviceCount() *int {
	val := os.Getenv("CUDA_VISIBLE_DEVICES")
	if val == "" {
		return nil
	}
	count := 0
	for _, device := range strings.Split(val, ",") {
		device = strings.TrimSpace(device)
		if device == "NoDevFiles" || strings.HasPrefix(device, "-") {
			break
		}
		count++
	}
	return &count
}
