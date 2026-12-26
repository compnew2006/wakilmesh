package store

import (
	"fmt"
	"testing"
	"time"

	"wakilmesh/internal/task"
)

// A burst of named assignments to one member must not start every
// accept clock at once: only OfferWindow tasks are offered, the
// rest wait in the maestro queue restricted to that member.
func TestOfferWindowParksBurstBeyondWindow(t *testing.T) {
	st, _ := openTemp(t)
	seedTeam(t, st)
	for i := 1; i <= 7; i++ {
		created := createNamed(t, st, fmt.Sprintf("burst-%d", i), "worker-a", task.SideEffectRepeatable)
		if i <= OfferWindow {
			if created.State != TaskAssigned || created.AssignedAt == nil {
				t.Fatalf("burst-%d = %+v, want assigned offer", i, created)
			}
		} else {
			if created.State != TaskAvailable || created.Assignee != "" ||
				len(created.Candidates) != 1 || created.Candidates[0] != "worker-a" ||
				created.AssignedAt != nil {
				t.Fatalf("burst-%d = %+v, want parked in queue for worker-a", i, created)
			}
		}
	}
	// Window full: the parked head is not dispatchable yet, even
	// with a fresh heartbeat.
	if err := st.TouchMember("worker-a", "", nil, t0); err != nil {
		t.Fatal(err)
	}
	parked, _, _ := st.GetTask("burst-4")
	members, err := st.AvailableMembers(parked, t0, 15*time.Minute)
	if err != nil || len(members) != 0 {
		t.Fatalf("members with full window = %v err=%v", members, err)
	}
	// Declining an offer opens the window; the parked head promotes.
	if _, err := st.RecordAccept("burst-1", "worker-a", false, "later", "env-d1", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	members, err = st.AvailableMembers(parked, t0.Add(time.Minute), 15*time.Minute)
	if err != nil || len(members) != 1 || members[0] != "worker-a" {
		t.Fatalf("members after decline = %v err=%v", members, err)
	}
	promoted, changed, err := st.DispatchTask("burst-4", "worker-a", t0.Add(2*time.Minute))
	if err != nil || !changed || promoted.State != TaskAssigned || promoted.Attempt != 1 ||
		promoted.AssignedAt == nil || !promoted.AssignedAt.Equal(t0.Add(2*time.Minute)) {
		t.Fatalf("promoted = %+v changed=%v err=%v", promoted, changed, err)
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
