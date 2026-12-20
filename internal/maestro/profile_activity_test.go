package maestro

import (
	"testing"
	"time"

	"wakilmesh/internal/store"
	"wakilmesh/internal/task"
)

// Live activity expiry (owner order 2026-12-21): idle/working
// show only while the heartbeat carrying them is fresh, working
// only while the named task is still in flight, and a sensitive
// task reads as plain "working" with no task id.
func TestLiveActivityExpiryAndMasking(t *testing.T) {
	now := time.Date(2026, 12, 21, 2, 0, 0, 0, time.UTC)
	fresh := now.Add(-time.Minute)
	stale := now.Add(-16 * time.Minute)
	window := 15 * time.Minute
	normal := []store.Task{{ID: "task-1", Sensitivity: task.SensitivityNormal}}
	sensitive := []store.Task{{ID: "task-1", Sensitivity: task.SensitivitySensitive}}

	cases := []struct {
		name     string
		member   store.Member
		inFlight []store.Task
		state    string
		taskID   string
	}{
		{"fresh idle", store.Member{ActivityState: "idle", ActivityAt: &fresh}, nil, "idle", ""},
		{"stale idle", store.Member{ActivityState: "idle", ActivityAt: &stale}, nil, "", ""},
		{"fresh working", store.Member{ActivityState: "working", ActivityTaskID: "task-1", ActivityAt: &fresh}, normal, "working", "task-1"},
		{"working finished task", store.Member{ActivityState: "working", ActivityTaskID: "task-1", ActivityAt: &fresh}, nil, "", ""},
		{"working sensitive task", store.Member{ActivityState: "working", ActivityTaskID: "task-1", ActivityAt: &fresh}, sensitive, "working", ""},
		{"stale working", store.Member{ActivityState: "working", ActivityTaskID: "task-1", ActivityAt: &stale}, normal, "", ""},
		{"never declared", store.Member{}, normal, "", ""},
	}
	for _, tc := range cases {
		state, taskID := liveActivity(tc.member, tc.inFlight, now, window)
		if state != tc.state || taskID != tc.taskID {
			t.Fatalf("%s: got (%q,%q), want (%q,%q)", tc.name, state, taskID, tc.state, tc.taskID)
		}
	}
}
