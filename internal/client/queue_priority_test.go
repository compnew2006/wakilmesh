package client_test

import (
	"context"
	"fmt"
	"testing"

	"wakilmesh/internal/protocol"
)

// Owner order 2026-12-29: notices never block work. A queue full
// of escalate notices plus one task: the task claims first and
// the notices arrive coalesced in the same claim, none lost.
func TestNoticesNeverBlockTaskAndCoalesce(t *testing.T) {
	f := newFixture(t, nil)
	f.join()
	for i := 1; i <= 24; i++ {
		f.deliverFromMaestro(fmt.Sprintf("notice-%d", i), protocol.MessageEscalate, "task-x",
			[]byte(fmt.Sprintf(`{"kind":"task_accept_confirmed","detail":"n%d"}`, i)))
	}
	f.deliverFromMaestro("work-1", protocol.MessageTaskAssign, "task-1", []byte(`{"title":"t","goal":"one","scope_of_work":"s","sensitivity":"normal","classification_reason":"routine","sensitive_actions":[],"owner_approval":"not_required","plan_revision":1,"side_effect_class":"repeatable","deliverable":"d","assignment_mode":"named","contract":{"context_handle":"ctx-task-1","file_scope":["scope_of_work"],"tools":["exec","read","write"],"time_budget_seconds":14400,"allowed_actions":["read","test","write"],"required_evidence":["execution_receipt"]}}`))
	for i := 0; i < 5; i++ {
		if _, err := f.client.PollOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	claimed, err := f.client.ClaimNext()
	if err != nil || claimed == nil || claimed.EnvelopeID != "work-1" {
		t.Fatalf("claimed = %+v err=%v, want work-1 first", claimed, err)
	}
	if len(claimed.Notices) != 24 {
		t.Fatalf("coalesced notices = %d, want 24", len(claimed.Notices))
	}
	if err := f.client.Done("work-1"); err != nil {
		t.Fatal(err)
	}
	again, err := f.client.ClaimNext()
	if err != nil || again != nil {
		t.Fatalf("notices woke again: %+v err=%v", again, err)
	}
}

// An urgent owner override (change of mind / cancel) jumps the
// whole local queue: notices and queued work alike.
func TestUrgentOverrideJumpsQueue(t *testing.T) {
	f := newFixture(t, nil)
	f.join()
	for i := 1; i <= 5; i++ {
		f.deliverFromMaestro(fmt.Sprintf("notice-%d", i), protocol.MessageEscalate, "task-x",
			[]byte(`{"kind":"note"}`))
	}
	f.deliverFromMaestro("work-1", protocol.MessageTaskAssign, "task-1", []byte(`{"title":"t","goal":"one","scope_of_work":"s","sensitivity":"normal","classification_reason":"routine","sensitive_actions":[],"owner_approval":"not_required","plan_revision":1,"side_effect_class":"repeatable","deliverable":"d","assignment_mode":"named","contract":{"context_handle":"ctx-task-1","file_scope":["scope_of_work"],"tools":["exec","read","write"],"time_budget_seconds":14400,"allowed_actions":["read","test","write"],"required_evidence":["execution_receipt"]}}`))
	f.deliverFromMaestro("urgent-1", protocol.MessageOwnerOverride, "task-1",
		[]byte(`{"action":"pause","detail":"owner changed his mind: stop"}`))
	for i := 0; i < 5; i++ {
		if _, err := f.client.PollOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	claimed, err := f.client.ClaimNext()
	if err != nil || claimed == nil || claimed.EnvelopeID != "urgent-1" {
		t.Fatalf("claimed = %+v err=%v, want urgent-1 first", claimed, err)
	}
	if len(claimed.Notices) != 5 {
		t.Fatalf("coalesced notices = %d, want 5", len(claimed.Notices))
	}
	if err := f.client.Done("urgent-1"); err != nil {
		t.Fatal(err)
	}
	next, err := f.client.ClaimNext()
	if err != nil || next == nil || next.EnvelopeID != "work-1" {
		t.Fatalf("next = %+v err=%v, want work-1 after urgent", next, err)
	}
}
