package jobenv

import "testing"

func TestCudaDeviceCountEndsAtNoDevice(t *testing.T) {
	for value, want := range map[string]int{"0": 1, "0,1": 2, "GPU-a,GPU-b": 2, "NoDevFiles": 0, "-1": 0, "0,-1,1": 1} {
		t.Setenv("CUDA_VISIBLE_DEVICES", value)
		if got := CudaDevices(); got == nil || *got != want {
			t.Errorf("%q: count = %v, want %d", value, got, want)
		}
	}
}
