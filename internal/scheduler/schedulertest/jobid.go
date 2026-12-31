package schedulertest

import (
	"testing"

	"github.com/condatainer/condatainer/internal/scheduler/model"
)

// JobIDs reads the IDs the way the scheduler k prints them.
func JobIDs(t *testing.T, k *model.Kind, texts ...string) []model.JobID {
	t.Helper()
	ids := make([]model.JobID, len(texts))
	for i, text := range texts {
		id, ok := k.ParseID(text)
		if !ok {
			t.Fatalf("%q is not a job ID of %s", text, k.Type)
		}
		ids[i] = id
	}
	return ids
}

// CheckJobIDs checks how a scheduler's IDs are read.
//   - An ID that is printed is the text it was read from.
//   - task is a task of array, tenth is a later one, and array covers both.
//   - None of the other texts is an ID.
func CheckJobIDs(t *testing.T, k *model.Kind, array, task, tenth string, others ...string) {
	t.Helper()
	ids := JobIDs(t, k, array, task, tenth)
	for i, text := range []string{array, task, tenth} {
		if ids[i].String() != text || ids[i].IsTask() != (i > 0) || ids[i].Whole() != ids[0] || !ids[0].Covers(ids[i]) {
			t.Errorf("%q is read as %+v", text, ids[i])
		}
		if i > 0 && model.CompareJobIDs(ids[i-1], ids[i]) >= 0 {
			t.Errorf("%s does not come before %s", ids[i-1], ids[i])
		}
	}
	if ids[1].Covers(ids[0]) || ids[1].Covers(ids[2]) {
		t.Errorf("%s names more than itself", ids[1])
	}
	for _, text := range others {
		if id, ok := k.ParseID(text); ok {
			t.Errorf("%q is read as the ID %+v", text, id)
		}
	}
}
