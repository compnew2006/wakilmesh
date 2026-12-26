package maestro

import (
	"context"
	"testing"
	"time"

	"wakilmesh/internal/protocol"
	"wakilmesh/internal/store"
	"wakilmesh/internal/task"
)

// Owner rule 2026-12-26: a task with no acceptance/reply for over
// an hour is automatically reassigned to another eligible member.
func TestCheckStuckAutoReassignsAfterOneHourNoReply(t *testing.T) {
	f := newFixture(t, Config{})
	f.registerDirect(t)
	ctx := context.Background()
	reviewerB := mustIdentity(t, "reviewer-b", protocol.RoleReviewer)
	if _, err := f.st.RegisterMember(reviewerB.Public(), protocol.CurrentSkillVersion, nil, "owner", t0); err != nil {
		t.Fatal(err)
	}
	if err := f.st.ConfirmFingerprint("reviewer-b", reviewerB.Fingerprint(), "owner", t0); err != nil {
		t.Fatal(err)
	}
	f.joinMailbox(t, "reviewer-b")

	if _, err := f.svc.AssignTask(ctx, assignParams("review-1", "reviewer-a", task.SideEffectRepeatable)); err != nil {
		t.Fatal(err)
	}
	// 59 minutes: still reviewer-a's, no move.
	f.now = t0.Add(59 * time.Minute)
	if err := f.st.TouchMember("reviewer-b", "", nil, f.now); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.CheckStuck(ctx); err != nil {
		t.Fatal(err)
	}
	got, _, _ := f.st.GetTask("review-1")
	if got.Assignee != "reviewer-a" {
		t.Fatalf("before hour assignee = %s", got.Assignee)
	}
	// Past the hour with reviewer-b present: auto-reassigned.
	f.now = t0.Add(61 * time.Minute)
	if err := f.st.TouchMember("reviewer-b", "", nil, f.now); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.CheckStuck(ctx); err != nil {
		t.Fatal(err)
	}
	got, _, _ = f.st.GetTask("review-1")
	if got.Assignee != "reviewer-b" || got.State != store.TaskAssigned || got.Attempt != 2 {
		t.Fatalf("after hour = %+v, want assigned to reviewer-b attempt 2", got)
	}
	if len(got.PastAssignees) != 1 || got.PastAssignees[0] != "reviewer-a" {
		t.Fatalf("past assignees = %v", got.PastAssignees)
	}
	alerts, err := f.st.ListAlerts(true)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, alert := range alerts {
		if alert.Kind == "task_auto_reassigned" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no task_auto_reassigned alert in %+v", alerts)
	}
}
