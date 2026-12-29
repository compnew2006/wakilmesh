package store

import (
	"fmt"
	"testing"
	"time"

	"wakilmesh/internal/task"
)

// Owner order 2026-12-29: the maestro sends every request at
// once; each member manages its own local queue. A burst of
// named assignments is all assigned immediately, none parked.
func TestBurstAllAssignedAtOnce(t *testing.T) {
	st, _ := openTemp(t)
	seedTeam(t, st)
	for i := 1; i <= 7; i++ {
		created := createNamed(t, st, fmt.Sprintf("burst-%d", i), "worker-a", task.SideEffectRepeatable)
		if created.State != TaskAssigned || created.Assignee != "worker-a" || created.AssignedAt == nil {
			t.Fatalf("burst-%d = %+v, want assigned immediately", i, created)
		}
	}
}

// Accept deadlines stagger by queue position so a pre-window burst
// does not time out as a block; the oldest keeps the plain window.
func TestStuckCandidatesStaggerAcceptDeadlineByPosition(t *testing.T) {
	st, _ := openTemp(t)
	seedTeam(t, st)
	for i := 1; i <= OfferWindow; i++ {
		createNamed(t, st, fmt.Sprintf("stag-%d", i), "worker-a", task.SideEffectRepeatable)
	}
	candidates, err := st.StuckCandidates(t0.Add(16*time.Minute), 15*time.Minute, 30*time.Minute, 10*time.Minute)
	if err != nil || len(candidates) != 1 || candidates[0].Task.ID != "stag-1" ||
		candidates[0].Reason != "accept_timeout" {
		t.Fatalf("at +16m candidates = %+v err=%v, want only stag-1", candidates, err)
	}
	candidates, err = st.StuckCandidates(t0.Add(31*time.Minute), 15*time.Minute, 30*time.Minute, 10*time.Minute)
	if err != nil || len(candidates) != 2 {
		t.Fatalf("at +31m candidates = %+v err=%v, want stag-1 and stag-2", candidates, err)
	}
	candidates, err = st.StuckCandidates(t0.Add(46*time.Minute), 15*time.Minute, 30*time.Minute, 10*time.Minute)
	if err != nil || len(candidates) != 3 {
		t.Fatalf("at +46m candidates = %+v err=%v, want all three", candidates, err)
	}
}
