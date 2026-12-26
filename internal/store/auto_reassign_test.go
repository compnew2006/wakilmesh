package store

import (
	"fmt"
	"testing"
	"time"

	"wakilmesh/internal/protocol"
	"wakilmesh/internal/task"
)

func seedMember(t *testing.T, st *Store, name string, role protocol.Role) {
	t.Helper()
	id := mustIdentity(t, name, role)
	if _, err := st.RegisterMember(id.Public(), protocol.CurrentSkillVersion, []string{"go"}, "owner", t0); err != nil {
		t.Fatal(err)
	}
	if err := st.ConfirmFingerprint(id.Member(), id.Fingerprint(), "owner", t0); err != nil {
		t.Fatal(err)
	}
}

// Owner rule 2026-12-26: no acceptance/reply for over an hour →
// reassign to another eligible member with capacity.
func TestAutoReassignCandidatesOneHourRule(t *testing.T) {
	st, _ := openTemp(t)
	seedTeam(t, st) // worker-a, reviewer-a
	seedMember(t, st, "reviewer-b", protocol.RoleReviewer)
	seedMember(t, st, "worker-b", protocol.RoleWorker)
	createNamed(t, st, "review-1", "reviewer-a", task.SideEffectRepeatable)
	// Alternate present and idle.
	if err := st.TouchMember("reviewer-b", "", nil, t0.Add(61*time.Minute)); err != nil {
		t.Fatal(err)
	}
	// Before the hour: nobody is a candidate.
	candidates, err := st.AutoReassignCandidates(t0.Add(59*time.Minute), time.Hour, 15*time.Minute, 3)
	if err != nil || len(candidates) != 0 {
		t.Fatalf("before hour = %+v err=%v", candidates, err)
	}
	// After the hour: same-role alternate chosen (not worker-b).
	candidates, err = st.AutoReassignCandidates(t0.Add(61*time.Minute), time.Hour, 15*time.Minute, 3)
	if err != nil || len(candidates) != 1 || candidates[0].Alternate != "reviewer-b" {
		t.Fatalf("after hour = %+v err=%v", candidates, err)
	}
}

// A burst of stale tasks must not flood one alternate past the
// offer window in a single sweep; the rest escalate (no alternate).
func TestAutoReassignCandidatesRespectOfferWindow(t *testing.T) {
	st, _ := openTemp(t)
	seedTeam(t, st)
	seedMember(t, st, "reviewer-b", protocol.RoleReviewer)
	for i := 1; i <= 5; i++ {
		// Bypass the offer window the way pre-window bursts did:
		// explicit reassignment is not windowed.
		createNamed(t, st, fmt.Sprintf("stale-%d", i), "worker-a", task.SideEffectRepeatable)
		if _, err := st.ReassignTask(fmt.Sprintf("stale-%d", i), "reviewer-a", "maestro", "burst", t0); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.TouchMember("reviewer-b", "", nil, t0.Add(61*time.Minute)); err != nil {
		t.Fatal(err)
	}
	candidates, err := st.AutoReassignCandidates(t0.Add(61*time.Minute), time.Hour, 15*time.Minute, 3)
	if err != nil || len(candidates) != 5 {
		t.Fatalf("candidates = %d err=%v", len(candidates), err)
	}
	withAlternate := 0
	for _, c := range candidates {
		if c.Alternate == "reviewer-b" {
			withAlternate++
		}
	}
	if withAlternate != OfferWindow {
		t.Fatalf("withAlternate = %d, want offer window %d", withAlternate, OfferWindow)
	}
}

// Past assignees are never chosen again (no ping-pong), and the
// attempt cap returns the task with no alternate for escalation.
func TestAutoReassignCandidatesNoPingPongAndCap(t *testing.T) {
	st, _ := openTemp(t)
	seedTeam(t, st)
	seedMember(t, st, "reviewer-b", protocol.RoleReviewer)
	createNamed(t, st, "review-1", "reviewer-a", task.SideEffectRepeatable)
	if _, err := st.ReassignTask("review-1", "reviewer-b", "maestro", "first move", t0); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"reviewer-a", "reviewer-b"} {
		if err := st.TouchMember(name, "", nil, t0.Add(61*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	candidates, err := st.AutoReassignCandidates(t0.Add(61*time.Minute), time.Hour, 15*time.Minute, 3)
	if err != nil || len(candidates) != 1 || candidates[0].Alternate != "" {
		t.Fatalf("ping-pong guard = %+v err=%v, want no alternate", candidates, err)
	}
	// Attempt cap: attempt 2 with cap 1 → escalate, no alternate.
	candidates, err = st.AutoReassignCandidates(t0.Add(61*time.Minute), time.Hour, 15*time.Minute, 1)
	if err != nil || len(candidates) != 1 || candidates[0].Alternate != "" {
		t.Fatalf("cap = %+v err=%v", candidates, err)
	}
}
