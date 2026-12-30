package jobenv

import (
	"os"
	"strconv"
	"strings"
)

// CudaDevices is the number of devices CUDA_VISIBLE_DEVICES names, or nil if it is unset or empty.
// A negative index or "NoDevFiles" names no device and ends the list, as CUDA reads it.
func CudaDevices() *int {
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

// IsInsideJob reports whether this process runs in a job of any scheduler.
func IsInsideJob() bool {
	for _, s := range Schedulers {
		if _, ok := os.LookupEnv(s.Job); ok {
			return true
		}
	}
	return false
}

// Int reads an environment variable and parses it as a positive int.
// Returns nil if unset, empty, or not a valid positive integer.
func Int(key string) *int {
	val := os.Getenv(key)
	if val == "" {
		return nil
	}
	n, err := strconv.Atoi(val)
	if err != nil || n <= 0 {
		return nil
	}
	return &n
}

// Int64 reads an environment variable and parses it as a positive int64.
// Returns nil if unset, empty, or not a valid positive integer.
func Int64(key string) *int64 {
	val := os.Getenv(key)
	if val == "" {
		return nil
	}
	n, err := strconv.ParseInt(val, 10, 64)
	if err != nil || n <= 0 {
		return nil
	}
	return &n
}
