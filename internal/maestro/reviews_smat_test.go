package maestro

import (
	"context"
	"strings"
	"testing"
	"time"

	"wakilmesh/internal/protocol"
	"wakilmesh/internal/store"
	"wakilmesh/internal/task"
)

// SMAT (owner order 2026-12-28) at the service surface: a member
// declares its own review pause/resume on the heartbeat, claims
// open review seats itself, and the maestro neither seats a
// paused member nor escalates on a known standstill.

func (f *fixture) heartbeatAvailability(t *testing.T, id *protocol.Identity, availability, envID string) {
	t.Helper()
	hb, err := protocol.NewHeartbeatEnvelope(id, f.maestro.Public(),
		protocol.HeartbeatPayload{
			SkillVersion: protocol.CurrentSkillVersion,
			Availability: availability,
		}, envID, envID, f.now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Submit(context.Background(), hb); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) reviewUnassignedAlerts(t *testing.T) int {
	t.Helper()
	alerts, err := f.st.ListAlerts(true)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, alert := range alerts {
		if strings.HasPrefix(alert.Kind, "review_unassigned") {
			n++
		}
	}
	return n
}

// Paused sole reviewer: the result waits, dispatch reports the
// known standstill and raises NO review_unassigned alert; the
// member's own resume heartbeat fills the seat without polling.
func TestPausedReviewerKnownStandstillAndResumeDispatch(t *testing.T) {
	f := newFixture(t, Config{})
	f.registerDirect(t) // only reviewer-a
	f.now = t0
	f.heartbeatAvailability(t, f.reviewer, protocol.AvailabilityPaused, "hb-pause-1")
	if member, _, _ := f.st.GetMember("reviewer-a"); !member.ReviewPaused {
		t.Fatal("pause declaration not recorded")
	}
	f.driveToResult(t, "task-p", task.SensitivityNormal)
	got, _, _ := f.st.GetTask("task-p")
	if got.State != store.TaskAwaitingReview {
		t.Fatalf("task = %+v, want awaiting_review", got)
	}
	if n := f.mailbox.inboxCount("reviewer-a"); n != 0 {
		t.Fatalf("paused reviewer was seated: inbox=%d", n)
	}
	if n := f.reviewUnassignedAlerts(t); n != 0 {
		t.Fatalf("known standstill raised %d review_unassigned alerts, want 0", n)
	}
	if _, err := f.svc.DispatchReview(context.Background(), "task-p", nil, ""); err == nil ||
		!strings.Contains(err.Error(), "known standstill") {
		t.Fatalf("dispatch err = %v, want known-standstill refusal", err)
	}
	if n := f.reviewUnassignedAlerts(t); n != 0 {
		t.Fatalf("repeat dispatch escalated a known standstill: %d alerts", n)
	}
	// Resume: the member's own declaration fills the seat.
	f.now = t0.Add(time.Hour)
	f.heartbeatAvailability(t, f.reviewer, protocol.AvailabilityAvailable, "hb-resume-1")
	if member, _, _ := f.st.GetMember("reviewer-a"); member.ReviewPaused {
		t.Fatal("resume declaration not recorded")
	}
	if n := f.mailbox.inboxCount("reviewer-a"); n != 1 {
		t.Fatalf("reviewer-a inbox=%d after resume, want 1 review request", n)
	}
	rounds, err := f.st.ReviewRounds("task-p")
	if err != nil || len(rounds) != 1 || len(rounds[0].Assignments) != 1 ||
		rounds[0].Assignments[0].Reviewer != "reviewer-a" {
		t.Fatalf("rounds after resume = %+v err=%v", rounds, err)
	}
}

// Self-claim: with the sole reviewer paused at result time and
// then resumed without the sweep seating (seat claimed first),
// an eligible member's review.claim seats it and the sealed
// request follows; the executor's claim and a second claim on
// the full round are refused with notices and change nothing.
func TestReviewSelfClaimSeatsEligibleOnly(t *testing.T) {
	f := newFixture(t, Config{})
	f.registerDirect(t)
	reviewerB := f.addReviewerB(t)
	// Both reviewers paused: result waits with no seat.
	f.now = t0
	f.heartbeatAvailability(t, f.reviewer, protocol.AvailabilityPaused, "hb-pause-a")
	f.heartbeatAvailability(t, reviewerB, protocol.AvailabilityPaused, "hb-pause-b")
	f.driveToResult(t, "task-c", task.SensitivityNormal)
	if n := f.reviewUnassignedAlerts(t); n != 0 {
		t.Fatalf("known standstill alerts = %d, want 0", n)
	}
	// A paused member's claim is refused (pause stands).
	f.now = t0.Add(10 * time.Minute)
	f.submitFrom(t, reviewerB, "env-claim-paused", protocol.MessageReviewClaim, "task-c",
		[]byte(`{"task_id":"task-c"}`))
	if rounds, _ := f.st.ReviewRounds("task-c"); len(rounds) != 0 {
		t.Fatalf("paused claim opened a round: %+v", rounds)
	}
	// Resume reviewer-b only in the store (no heartbeat sweep):
	// the claim itself must seat it.
	if err := f.st.TouchHeartbeatState("reviewer-b", protocol.CurrentSkillVersion,
		nil, nil, protocol.AvailabilityAvailable, f.now); err != nil {
		t.Fatal(err)
	}
	f.submitFrom(t, reviewerB, "env-claim-1", protocol.MessageReviewClaim, "task-c",
		[]byte(`{"task_id":"task-c"}`))
	rounds, err := f.st.ReviewRounds("task-c")
	if err != nil || len(rounds) != 1 || len(rounds[0].Assignments) != 1 ||
		rounds[0].Assignments[0].Reviewer != "reviewer-b" {
		t.Fatalf("rounds after claim = %+v err=%v, want reviewer-b seated", rounds, err)
	}
	foundRequest := false
	for _, body := range f.mailboxBodies("reviewer-b") {
		if env, err := protocol.Decode([]byte(body)); err == nil &&
			env.Type == protocol.MessageReviewRequest {
			foundRequest = true
		}
	}
	if !foundRequest {
		t.Fatal("claimer did not receive the sealed review.request")
	}
	// Executor claim refused; full-round claim refused.
	workerBefore := f.mailbox.inboxCount("worker-a")
	f.submitFrom(t, f.worker, "env-claim-self", protocol.MessageReviewClaim, "task-c",
		[]byte(`{"task_id":"task-c"}`))
	if got := f.mailbox.inboxCount("worker-a"); got != workerBefore+1 {
		t.Fatalf("executor claim refusal notice missing: inbox %d -> %d", workerBefore, got)
	}
	if err := f.st.TouchHeartbeatState("reviewer-a", protocol.CurrentSkillVersion,
		nil, nil, protocol.AvailabilityAvailable, f.now); err != nil {
		t.Fatal(err)
	}
	f.submitFrom(t, f.reviewer, "env-claim-full", protocol.MessageReviewClaim, "task-c",
		[]byte(`{"task_id":"task-c"}`))
	rounds, _ = f.st.ReviewRounds("task-c")
	if len(rounds) != 1 || len(rounds[0].Assignments) != 1 {
		t.Fatalf("full-round claim changed the round: %+v", rounds)
	}
	// Claim direction: addressed to another member, refused.
	peer := sealedEnv(t, reviewerB, f.reviewer.Public(), "env-claim-peer",
		protocol.MessageReviewClaim, "task-c", []byte(`{"task_id":"task-c"}`), f.now)
	if _, err := f.svc.Submit(context.Background(), peer); err == nil {
		t.Fatal("review.claim to another member was relayed")
	}
}

// D1 (instinct781 review of PR #85): the sensitivity-raise top-up
// must not escalate a known standstill either. An owner-approved
// task lowered to normal, result seated with one reviewer, the
// second reviewer declared-paused: raising back to sensitive
// widens the quorum, top-up stands still behind the pause, and
// no review_unassigned alert is raised.
func TestRaiseTopUpKnownStandstillNoAlert(t *testing.T) {
	f := newFixture(t, Config{})
	f.registerDirect(t)
	reviewerB := f.addReviewerB(t)
	ctx := context.Background()
	params := assignParams("task-r", "worker-a", task.SideEffectRepeatable)
	params.Assign.Sensitivity = task.SensitivitySensitive
	created, err := f.svc.AssignTask(ctx, params)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.svc.DecideOwnerApproval(ctx, created.OwnerApprovalID, true, "owner approved"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.LowerSensitivity(ctx, "task-r", task.SensitivityNormal, "owner lowers"); err != nil {
		t.Fatal(err)
	}
	f.now = t0
	f.heartbeatAvailability(t, reviewerB, protocol.AvailabilityPaused, "hb-pause-r")
	f.now = t0.Add(time.Minute)
	f.submitFrom(t, f.worker, "env-acc-task-r", protocol.MessageTaskAccept, "task-r",
		[]byte(`{"accepted":true,"plan_revision":1}`))
	f.now = t0.Add(2 * time.Minute)
	f.submitFrom(t, f.worker, "env-result-task-r", protocol.MessageTaskResult, "task-r",
		[]byte(`{"outcome":"done","evidence":"tests green","open_risks":[],"plan_revision":1,"context_handle":"ctx-task-r","verification":[{"kind":"execution_receipt","detail":"ran it"}]}`))
	rounds, err := f.st.ReviewRounds("task-r")
	if err != nil || len(rounds) != 1 || len(rounds[0].Assignments) != 1 {
		t.Fatalf("rounds before raise = %+v err=%v, want one seat", rounds, err)
	}
	f.now = t0.Add(3 * time.Minute)
	raised, err := f.svc.RaiseSensitivity(ctx, "task-r", "reviewer-a", "touches payments after all")
	if err != nil {
		t.Fatal(err)
	}
	if raised.Sensitivity != task.SensitivitySensitive {
		t.Fatalf("raised = %+v, want sensitive", raised)
	}
	// Approving the raise gate runs the top-up dispatch: the
	// second seat stands still behind reviewer-b's declared
	// pause and must not escalate.
	if raised.OwnerApprovalID != "" {
		if _, _, err := f.svc.DecideOwnerApproval(ctx, raised.OwnerApprovalID, true, "owner approved raise"); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.reviewUnassignedAlerts(t); n != 0 {
		t.Fatalf("raise top-up behind declared pause raised %d review_unassigned alerts, want 0", n)
	}
	rounds, _ = f.st.ReviewRounds("task-r")
	if len(rounds) != 1 || rounds[0].Round.Required != 2 || len(rounds[0].Assignments) != 1 {
		t.Fatalf("rounds after raise = %+v, want widened quorum 2 with the one held seat", rounds)
	}
}
