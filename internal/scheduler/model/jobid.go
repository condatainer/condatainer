package model

import (
	"errors"
	"fmt"
	"strings"
)

// ErrNotJobID is returned for text that is not a job ID of the scheduler it was given to.
var ErrNotJobID = errors.New("not a job ID")

// JobID names a job, an array or one task of an array, in the scheduler's own form. Kind.ParseID reads one.
type JobID struct {
	Job  string // the job, or the whole array
	Task string // the ID of the task, array included, "" for a job or a whole array
}

// String is the ID as the scheduler prints it and takes it.
func (id JobID) String() string {
	if id.Task != "" {
		return id.Task
	}
	return id.Job
}

// IsTask reports whether the ID names one task of an array.
func (id JobID) IsTask() bool { return id.Task != "" }

// Whole is the ID of the array a task is in, and the ID itself for any other job.
func (id JobID) Whole() JobID { return JobID{Job: id.Job} }

// Covers reports whether id names other: the same job or task, or the array other is a task of.
func (id JobID) Covers(other JobID) bool { return id == other || id == other.Whole() }

// readID is ParseID for text that has to be an ID, such as one a file keeps.
func (k *Kind) readID(text string) (JobID, error) {
	id, ok := k.ParseID(text)
	if !ok {
		return JobID{}, fmt.Errorf("%w of %s: %q", ErrNotJobID, k.Type, text)
	}
	return id, nil
}

// CompareJobIDs orders IDs by job, then by task. An array comes before its tasks.
func CompareJobIDs(a, b JobID) int {
	if c := compareNumbered(a.Job, b.Job); c != 0 {
		return c
	}
	return compareNumbered(a.Task, b.Task)
}

// compareNumbered compares two texts with each run of digits in them as one number, so "9" comes before "10".
func compareNumbered(a, b string) int {
	for a != "" && b != "" {
		na, nb := leadingDigits(a), leadingDigits(b)
		if na == "" || nb == "" {
			if a[0] != b[0] {
				return strings.Compare(a[:1], b[:1])
			}
			a, b = a[1:], b[1:]
			continue
		}
		a, b = a[len(na):], b[len(nb):]
		na, nb = strings.TrimLeft(na, "0"), strings.TrimLeft(nb, "0")
		if len(na) != len(nb) {
			return len(na) - len(nb)
		}
		if c := strings.Compare(na, nb); c != 0 {
			return c
		}
	}
	return len(a) - len(b)
}

// leadingDigits is the digits s starts with.
func leadingDigits(s string) string { return s[:len(s)-len(strings.TrimLeft(s, "0123456789"))] }
