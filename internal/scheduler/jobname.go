package scheduler

import "regexp"

var jobNameUnfit = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// SanitizeJobName makes a derived name valid by replacing each character a job name may not hold with '-'.
func SanitizeJobName(name string) string {
	return jobNameUnfit.ReplaceAllString(name, "-")
}
