package store

import (
	"strings"
	"testing"
	"time"

	"wakilmesh/internal/protocol"
	"wakilmesh/internal/task"
)

// SMAT + past-assignee fix (owner order 2026-12-28): a past
// assignee who never delivered a result may review another
// member's result; one who delivered stays barred; a member's
// self-declared review pause removes it from new seats until it
// resumes itself.

// The queue-blocking case: reviewer-b held the assignment, was
// reassigned away without delivering, worker-a delivered. Before
// the fix reviewer-b was excluded as past assignee and the task
// had no eligible reviewer but reviewer-a; now reviewer-b is
// eligible, can be seated, and its verdict counts.
func TestPastAssigneeWithoutDeliveryMayReview(t *testing.T) {
	st, _ := openTemp(t)
	seedTeam(t, st)
	addReviewer(t, st, "reviewer-b")
	createTaskSens(t, st, "task-past", "reviewer-b", task.SensitivityNormal)
	if _, err := st.ReassignTask("task-past", "worker-a", "maestro",
		"reviewer-b did not accept; one-hour rule", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	runToResult(t, st, "task-past", "worker-a", "env-rpast", t0.Add(2*time.Minute))
	got, _, err := st.GetTask("task-past")
	if err != nil {
		t.Fatal(err)
	}
	if !containsName(got.PastAssignees, "reviewer-b") {
		t.Fatalf("past assignees = %v, want reviewer-b recorded", got.PastAssignees)
	}
	names := eligibleNames(t, st, "task-past", t0.Add(4*time.Minute))
	if !containsName(names, "reviewer-b") {
		t.Fatalf("eligible = %v, want reviewer-b (past assignee, no delivery)", names)
	}
	if _, err := st.OpenReview("task-past", []string{"reviewer-b"}, "maestro", t0.Add(4*time.Minute)); err != nil {
		t.Fatal(err)
	}
	out, err := st.recordTaskEvent("task-past", "reviewer-b", "env-vpast",
		verdictEvent(task.VerdictAccept, "env-rpast", 1), t0.Add(5*time.Minute))
	if err != nil || out.ReviewState != ReviewAccepted {
		t.Fatalf("verdict = %+v err=%v, want accepted", out, err)
	}
}

// Authorship still bars: reviewer-b delivered round 1's result,
// the round went to repair, worker-a delivered round 2.
// reviewer-b is a past assignee WITH a delivery — ineligible,
// unseatable, and its verdict is refused as self-review.
func TestPastAssigneeWithDeliveryStillBarred(t *testing.T) {
	st, _ := openTemp(t)
	seedTeam(t, st)
	addReviewer(t, st, "reviewer-b")
	createTaskSens(t, st, "task-auth", "reviewer-b", task.SensitivityNormal)
	runToResult(t, st, "task-auth", "reviewer-b", "env-rauth1", t0)
	if _, err := st.OpenReview("task-auth", []string{"reviewer-a"}, "maestro", t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	out, err := st.recordTaskEvent("task-auth", "reviewer-a", "env-vauth1",
		verdictEvent(task.VerdictRepair, "env-rauth1", 1), t0.Add(3*time.Minute))
	if err != nil || out.ReviewState != ReviewRepair {
		t.Fatalf("repair verdict = %+v err=%v", out, err)
	}
	if _, _, err := st.MarkStuck("task-auth", "reviewer-b cannot repair", t0.Add(4*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReassignTask("task-auth", "worker-a", "maestro",
		"repair by worker-a", t0.Add(4*time.Minute)); err != nil {
		t.Fatal(err)
	}
	runToResult(t, st, "task-auth", "worker-a", "env-rauth2", t0.Add(5*time.Minute))
	names := eligibleNames(t, st, "task-auth", t0.Add(7*time.Minute))
	if containsName(names, "reviewer-b") {
		t.Fatalf("eligible = %v, reviewer-b delivered round 1 and must stay barred", names)
	}
	if _, err := st.OpenReview("task-auth", []string{"reviewer-b"}, "maestro", t0.Add(7*time.Minute)); err == nil {
		t.Fatal("seating a past assignee who delivered was accepted")
	}
	if _, err := st.OpenReview("task-auth", []string{"reviewer-a"}, "maestro", t0.Add(7*time.Minute)); err != nil {
		t.Fatal(err)
	}
	out, err = st.recordTaskEvent("task-auth", "reviewer-b", "env-vauth2",
		verdictEvent(task.VerdictAccept, "env-rauth2", 2), t0.Add(8*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if out.Decline != "self_review" {
		t.Fatalf("verdict from delivering past assignee decline = %q, want self_review", out.Decline)
	}
}

// Self-declared pause: the only reviewer pauses on its heartbeat
// — no new seat, named by PausedEligibleReviewers (the known
// standstill), seating refused naming the pause; resume on its
// own heartbeat restores eligibility. Both transitions audited.
func TestReviewPauseAndResume(t *testing.T) {
	st, _ := openTemp(t)
	seedTeam(t, st)
	createTaskSens(t, st, "task-pause", "worker-a", task.SensitivityNormal)
	runToResult(t, st, "task-pause", "worker-a", "env-rpause", t0)
	if names := eligibleNames(t, st, "task-pause", t0.Add(2*time.Minute)); !containsName(names, "reviewer-a") {
		t.Fatalf("eligible before pause = %v, want reviewer-a", names)
	}
	if err := st.TouchHeartbeatState("reviewer-a", protocol.CurrentSkillVersion,
		nil, nil, protocol.AvailabilityPaused, t0.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	member, _, err := st.GetMember("reviewer-a")
	if err != nil || !member.ReviewPaused || member.ReviewPausedAt == nil {
		t.Fatalf("member after pause = %+v err=%v", member, err)
	}
	if names := eligibleNames(t, st, "task-pause", t0.Add(4*time.Minute)); containsName(names, "reviewer-a") {
		t.Fatalf("paused reviewer still eligible: %v", names)
	}
	paused, err := st.PausedEligibleReviewers("task-pause", t0.Add(4*time.Minute))
	if err != nil || len(paused) != 1 || paused[0] != "reviewer-a" {
		t.Fatalf("paused eligible = %v err=%v, want [reviewer-a]", paused, err)
	}
	if _, err := st.OpenReview("task-pause", []string{"reviewer-a"}, "maestro", t0.Add(4*time.Minute)); err == nil ||
		!strings.Contains(err.Error(), "declared a review pause") {
		t.Fatalf("seating paused reviewer err = %v, want pause refusal", err)
	}
	// A heartbeat without availability keeps the pause (silence
	// never resumes a member).
	if err := st.TouchHeartbeatState("reviewer-a", protocol.CurrentSkillVersion,
		nil, nil, "", t0.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if member, _, _ := st.GetMember("reviewer-a"); !member.ReviewPaused {
		t.Fatal("undeclared heartbeat cleared the pause")
	}
	if err := st.TouchHeartbeatState("reviewer-a", protocol.CurrentSkillVersion,
		nil, nil, protocol.AvailabilityAvailable, t0.Add(6*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if member, _, _ := st.GetMember("reviewer-a"); member.ReviewPaused || member.ReviewPausedAt != nil {
		t.Fatalf("member after resume = %+v, want pause cleared", member)
	}
	if names := eligibleNames(t, st, "task-pause", t0.Add(7*time.Minute)); !containsName(names, "reviewer-a") {
		t.Fatalf("eligible after resume = %v, want reviewer-a", names)
	}
	entries, err := st.AuditEntries(0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	changes := 0
	for _, e := range entries {
		if e.Kind == "member.review_pause_changed" && e.Actor == "reviewer-a" {
			changes++
		}
	}
	if changes != 2 {
		t.Fatalf("pause-change audit entries = %d, want 2 (pause + resume)", changes)
	}
	if err := st.VerifyAudit(); err != nil {
		t.Fatal(err)
	}
}

// A pause never cancels a seat already held: seated, then paused,
// the verdict still counts.
func TestPauseKeepsHeldSeatVerdict(t *testing.T) {
	st, _ := openTemp(t)
	seedTeam(t, st)
	createTaskSens(t, st, "task-held", "worker-a", task.SensitivityNormal)
	runToResult(t, st, "task-held", "worker-a", "env-rheld", t0)
	if _, err := st.OpenReview("task-held", []string{"reviewer-a"}, "maestro", t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := st.TouchHeartbeatState("reviewer-a", protocol.CurrentSkillVersion,
		nil, nil, protocol.AvailabilityPaused, t0.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	out, err := st.recordTaskEvent("task-held", "reviewer-a", "env-vheld",
		verdictEvent(task.VerdictAccept, "env-rheld", 1), t0.Add(4*time.Minute))
	if err != nil || out.ReviewState != ReviewAccepted {
		t.Fatalf("held-seat verdict after pause = %+v err=%v, want accepted", out, err)
	}
}
