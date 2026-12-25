package store

import (
	"strings"
	"testing"
	"time"

	"wakilmesh/internal/protocol"
	"wakilmesh/internal/task"
)

// Ordinary review fallback (owner decision 2026-12-25): a worker
// may review only a task explicitly marked ordinary_fallback at
// sensitivity normal after it waited OrdinaryFallbackWait in
// awaiting_review, present and unoccupied, never the executor.
// Everything else keeps the reviewer-only rule.

func addWorker(t *testing.T, st *Store, name string) {
	t.Helper()
	id := mustIdentity(t, name, protocol.RoleWorker)
	if _, err := st.RegisterMember(id.Public(), protocol.CurrentSkillVersion, nil, "owner", t0); err != nil {
		t.Fatal(err)
	}
	if err := st.ConfirmFingerprint(name, id.Fingerprint(), "owner", t0); err != nil {
		t.Fatal(err)
	}
}

func touch(t *testing.T, st *Store, name string, at time.Time) {
	t.Helper()
	if err := st.TouchHeartbeat(name, protocol.CurrentSkillVersion, at); err != nil {
		t.Fatal(err)
	}
}

func eligibleNames(t *testing.T, st *Store, taskID string, at time.Time) []string {
	t.Helper()
	names, err := st.EligibleReviewers(taskID, at)
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// Marked normal task: worker ineligible before the wait, eligible
// at exactly OrdinaryFallbackWait after entering awaiting_review,
// qualified reviewer eligible immediately and listed first. The
// mark applied after the result does not restart the wait, and
// the fallback closure is documented in the seat, the review
// detail note, and the audit record.
func TestOrdinaryFallbackAfterWaitAndClosureDocumented(t *testing.T) {
	st, _ := openTemp(t)
	seedTeam(t, st)
	addWorker(t, st, "worker-b")
	createTaskSens(t, st, "task-ord", "worker-a", task.SensitivityNormal)
	runToResult(t, st, "task-ord", "worker-a", "env-rord", t0)
	// Result landed at t0+1m; that is the wait start.
	got, _, err := st.GetTask("task-ord")
	if err != nil {
		t.Fatal(err)
	}
	if got.AwaitingReviewSince == nil || !got.AwaitingReviewSince.Equal(t0.Add(time.Minute)) {
		t.Fatalf("awaiting_review_since = %v, want %v", got.AwaitingReviewSince, t0.Add(time.Minute))
	}
	// Mark two hours later: the wait already ran from the
	// transition, marking must not restart it.
	markAt := t0.Add(time.Minute + OrdinaryFallbackWait)
	touch(t, st, "worker-b", markAt)
	if names := eligibleNames(t, st, "task-ord", markAt); containsName(names, "worker-b") {
		t.Fatalf("unmarked task listed worker-b eligible: %v", names)
	}
	if _, err := st.SetOrdinaryFallback("task-ord", true, "maestro",
		"customer voice transcription, ordinary work", markAt); err != nil {
		t.Fatal(err)
	}
	names := eligibleNames(t, st, "task-ord", markAt)
	if len(names) != 2 || names[0] != "reviewer-a" || names[1] != "worker-b" {
		t.Fatalf("eligible = %v, want [reviewer-a worker-b] (qualified first)", names)
	}
	detail, err := st.OpenReview("task-ord", []string{"worker-b"}, "maestro", markAt)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Assignments) != 1 || !detail.Assignments[0].OrdinaryFallback {
		t.Fatalf("fallback seat not recorded: %+v", detail.Assignments)
	}
	if detail.OrdinaryFallbackNote() != OrdinaryFallbackClosureNote {
		t.Fatalf("detail note = %q, want %q", detail.OrdinaryFallbackNote(), OrdinaryFallbackClosureNote)
	}
	out, err := st.recordTaskEvent("task-ord", "worker-b", "env-vord",
		verdictEvent(task.VerdictAccept, "env-rord", 1), markAt.Add(time.Minute))
	if err != nil || out.ReviewState != ReviewAccepted {
		t.Fatalf("fallback verdict = %+v err=%v", out, err)
	}
	got, _, _ = st.GetTask("task-ord")
	if got.State != TaskAccepted {
		t.Fatalf("task after fallback accept = %+v", got)
	}
	rounds, err := st.ReviewRounds("task-ord")
	if err != nil || len(rounds) != 1 || !rounds[0].HasOrdinaryFallbackSeat() ||
		rounds[0].OrdinaryFallbackNote() != OrdinaryFallbackClosureNote {
		t.Fatalf("review detail after close = %+v err=%v", rounds, err)
	}
	entries, err := st.AuditEntries(0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var sawMark, sawClosure bool
	for _, e := range entries {
		if e.Kind == "task.ordinary_fallback" &&
			strings.Contains(e.Detail, "customer voice transcription") {
			sawMark = true
		}
		if e.Kind == "review.accepted" &&
			strings.Contains(e.Detail, OrdinaryFallbackClosureNote) {
			sawClosure = true
		}
	}
	if !sawMark || !sawClosure {
		t.Fatalf("audit mark=%v closure-note=%v, want both", sawMark, sawClosure)
	}
	if err := st.VerifyAudit(); err != nil {
		t.Fatal(err)
	}
}

// Before the wait a marked task still refuses a worker seat, and
// an unmarked task (code review) refuses one however long it
// waits.
func TestOrdinaryFallbackBeforeWaitAndUnmarkedNever(t *testing.T) {
	st, _ := openTemp(t)
	seedTeam(t, st)
	addWorker(t, st, "worker-b")

	createTaskSens(t, st, "task-ord", "worker-a", task.SensitivityNormal)
	if _, err := st.SetOrdinaryFallback("task-ord", true, "owner",
		"ordinary customer analysis", t0); err != nil {
		t.Fatal(err)
	}
	runToResult(t, st, "task-ord", "worker-a", "env-rord", t0)
	early := t0.Add(time.Minute + OrdinaryFallbackWait - time.Minute)
	touch(t, st, "worker-b", early)
	if names := eligibleNames(t, st, "task-ord", early); containsName(names, "worker-b") {
		t.Fatalf("worker-b eligible before wait: %v", names)
	}
	if _, err := st.OpenReview("task-ord", []string{"worker-b"}, "maestro", early); err == nil ||
		!strings.Contains(err.Error(), "ordinary fallback") {
		t.Fatalf("early fallback seat err = %v", err)
	}
	// Qualified reviewer is eligible immediately, wait or not.
	if names := eligibleNames(t, st, "task-ord", t0.Add(2*time.Minute)); !containsName(names, "reviewer-a") {
		t.Fatalf("qualified reviewer not immediately eligible: %v", names)
	}

	createTaskSens(t, st, "task-code", "worker-a", task.SensitivityNormal)
	runToResult(t, st, "task-code", "worker-a", "env-rcode", t0)
	late := t0.Add(72 * time.Hour)
	touch(t, st, "worker-b", late)
	if names := eligibleNames(t, st, "task-code", late); containsName(names, "worker-b") {
		t.Fatalf("unmarked code-review task listed worker-b after 72h: %v", names)
	}
	if _, err := st.OpenReview("task-code", []string{"worker-b"}, "maestro", late); err == nil ||
		!strings.Contains(err.Error(), "not marked ordinary_fallback") {
		t.Fatalf("unmarked fallback seat err = %v", err)
	}
}

// Sensitive/large work can never carry the mark, and raising a
// marked task to sensitive ends fallback eligibility at once.
func TestOrdinaryFallbackSensitiveRefused(t *testing.T) {
	st, _ := openTemp(t)
	seedTeam(t, st)
	addWorker(t, st, "worker-b")

	createTaskSens(t, st, "task-sens", "worker-a", task.SensitivitySensitive)
	if _, err := st.SetOrdinaryFallback("task-sens", true, "owner", "ordinary", t0); err == nil {
		t.Fatal("sensitive task marked ordinary_fallback")
	}
	createTaskSens(t, st, "task-large", "worker-a", task.SensitivityLarge)
	if _, err := st.SetOrdinaryFallback("task-large", true, "owner", "ordinary", t0); err == nil {
		t.Fatal("large task marked ordinary_fallback")
	}
	if _, err := st.CreateTask(CreateTaskParams{
		ID: "task-born-sens", Title: "Born sensitive", Mode: task.ModeNamed,
		Assignee: "worker-a", Sensitivity: task.SensitivitySensitive,
		ClassificationReason: "classified", SideEffectClass: task.SideEffectRepeatable,
		AssignPayload: []byte(`{"title":"x"}`), Actor: "maestro",
		OrdinaryFallback: true,
	}, t0); err == nil {
		t.Fatal("sensitive task created with ordinary_fallback")
	}

	createTaskSens(t, st, "task-ord", "worker-a", task.SensitivityNormal)
	if _, err := st.SetOrdinaryFallback("task-ord", true, "owner", "ordinary", t0); err != nil {
		t.Fatal(err)
	}
	runToResult(t, st, "task-ord", "worker-a", "env-rord", t0)
	late := t0.Add(time.Minute + OrdinaryFallbackWait)
	touch(t, st, "worker-b", late)
	if names := eligibleNames(t, st, "task-ord", late); !containsName(names, "worker-b") {
		t.Fatalf("worker-b not eligible before raise: %v", names)
	}
	if _, err := st.RaiseSensitivity("task-ord", "worker-a", "contains secrets", late); err != nil {
		t.Fatal(err)
	}
	if names := eligibleNames(t, st, "task-ord", late); containsName(names, "worker-b") {
		t.Fatalf("worker-b still eligible after sensitivity raise: %v", names)
	}
}

// Executor, stale presence, and load each refuse a fallback seat;
// a fresh, unoccupied worker passes.
func TestOrdinaryFallbackExecutorStaleBusyRefused(t *testing.T) {
	st, _ := openTemp(t)
	seedTeam(t, st)
	addWorker(t, st, "worker-b")
	late := t0.Add(time.Minute + OrdinaryFallbackWait)

	// Executor: worker-b ran the marked task itself.
	createTaskSens(t, st, "task-self", "worker-b", task.SensitivityNormal)
	if _, err := st.SetOrdinaryFallback("task-self", true, "owner", "ordinary", t0); err != nil {
		t.Fatal(err)
	}
	runToResult(t, st, "task-self", "worker-b", "env-rself", t0)
	touch(t, st, "worker-b", late)
	if _, err := st.OpenReview("task-self", []string{"worker-b"}, "maestro", late); err == nil ||
		!strings.Contains(err.Error(), "no self-review") {
		t.Fatalf("executor fallback seat err = %v", err)
	}

	createTaskSens(t, st, "task-ord", "worker-a", task.SensitivityNormal)
	if _, err := st.SetOrdinaryFallback("task-ord", true, "owner", "ordinary", t0); err != nil {
		t.Fatal(err)
	}
	runToResult(t, st, "task-ord", "worker-a", "env-rord", t0)

	// Stale heartbeat: last seen at late, checked past the
	// presence present window.
	staleAt := late.Add(OrdinaryFallbackSeenWithin + time.Minute)
	if _, err := st.OpenReview("task-ord", []string{"worker-b"}, "maestro", staleAt); err == nil ||
		!strings.Contains(err.Error(), "not present") {
		t.Fatalf("stale fallback seat err = %v", err)
	}

	// Busy: fresh heartbeat but an occupying running task.
	late = staleAt
	touch(t, st, "worker-b", late)
	createTaskSens(t, st, "task-busy", "worker-b", task.SensitivityNormal)
	if out, err := st.RecordAccept("task-busy", "worker-b", true, "", "env-acc-busy", late); err != nil || !out.Accepted {
		t.Fatalf("busy accept = %+v err=%v", out, err)
	}
	if _, err := st.OpenReview("task-ord", []string{"worker-b"}, "maestro", late); err == nil ||
		!strings.Contains(err.Error(), "occupied") {
		t.Fatalf("busy fallback seat err = %v", err)
	}
	if names := eligibleNames(t, st, "task-ord", late); containsName(names, "worker-b") {
		t.Fatalf("busy worker-b listed eligible: %v", names)
	}
}

// One fallback seat at a time: holding an unrecorded seat on
// another marked task refuses a second, and unmarking withdraws
// eligibility.
func TestOrdinaryFallbackOneSeatAndUnmark(t *testing.T) {
	st, _ := openTemp(t)
	seedTeam(t, st)
	addWorker(t, st, "worker-b")
	late := t0.Add(time.Minute + OrdinaryFallbackWait)
	for _, id := range []string{"task-ord-1", "task-ord-2"} {
		createTaskSens(t, st, id, "worker-a", task.SensitivityNormal)
		if _, err := st.SetOrdinaryFallback(id, true, "owner", "ordinary", t0); err != nil {
			t.Fatal(err)
		}
		runToResult(t, st, id, "worker-a", "env-r-"+id, t0)
	}
	touch(t, st, "worker-b", late)
	if _, err := st.OpenReview("task-ord-1", []string{"worker-b"}, "maestro", late); err != nil {
		t.Fatal(err)
	}
	if _, err := st.OpenReview("task-ord-2", []string{"worker-b"}, "maestro", late); err == nil ||
		!strings.Contains(err.Error(), "unrecorded review seat") {
		t.Fatalf("second fallback seat err = %v", err)
	}
	// Unmark the second task: even after the seat frees, no
	// fallback eligibility remains.
	if _, err := st.SetOrdinaryFallback("task-ord-2", false, "owner", "not ordinary after all", late); err != nil {
		t.Fatal(err)
	}
	if names := eligibleNames(t, st, "task-ord-2", late); containsName(names, "worker-b") {
		t.Fatalf("unmarked task listed worker-b: %v", names)
	}
}

// Pre-v18 rows have no awaiting_review_since: updated_at is the
// documented stand-in for the wait start.
func TestOrdinaryFallbackLegacyRowUsesUpdatedAt(t *testing.T) {
	st, _ := openTemp(t)
	seedTeam(t, st)
	addWorker(t, st, "worker-b")
	createTaskSens(t, st, "task-ord", "worker-a", task.SensitivityNormal)
	if _, err := st.SetOrdinaryFallback("task-ord", true, "owner", "ordinary", t0); err != nil {
		t.Fatal(err)
	}
	runToResult(t, st, "task-ord", "worker-a", "env-rord", t0)
	// Simulate a pre-v18 row: no transition stamp, last update
	// at the result time.
	if _, err := st.db.Exec(
		`UPDATE tasks SET awaiting_review_since = NULL WHERE task_id = 'task-ord'`); err != nil {
		t.Fatal(err)
	}
	late := t0.Add(time.Minute + OrdinaryFallbackWait)
	touch(t, st, "worker-b", late)
	if names := eligibleNames(t, st, "task-ord", late); !containsName(names, "worker-b") {
		t.Fatalf("legacy row worker-b not eligible from updated_at: %v", names)
	}
	early := t0.Add(time.Minute + time.Hour)
	touch(t, st, "worker-b", early)
	if names := eligibleNames(t, st, "task-ord", early); containsName(names, "worker-b") {
		t.Fatalf("legacy row worker-b eligible before wait from updated_at: %v", names)
	}
}

// A vanished qualified seat on a marked task can be replaced by
// a fallback worker once the wait has run; the seat record
// carries the fallback mark.
func TestOrdinaryFallbackReplaceSeat(t *testing.T) {
	st, _ := openTemp(t)
	seedTeam(t, st)
	addWorker(t, st, "worker-b")
	createTaskSens(t, st, "task-ord", "worker-a", task.SensitivityNormal)
	if _, err := st.SetOrdinaryFallback("task-ord", true, "owner", "ordinary", t0); err != nil {
		t.Fatal(err)
	}
	runToResult(t, st, "task-ord", "worker-a", "env-rord", t0)
	if _, err := st.OpenReview("task-ord", []string{"reviewer-a"}, "maestro", t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	late := t0.Add(time.Minute + OrdinaryFallbackWait)
	touch(t, st, "worker-b", late)
	detail, err := st.ReplaceReviewer("task-ord", "reviewer-a", "worker-b",
		"maestro", "qualified reviewer absent past the fallback wait", late)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.Assignments) != 1 || detail.Assignments[0].Reviewer != "worker-b" ||
		!detail.Assignments[0].OrdinaryFallback {
		t.Fatalf("replaced seat = %+v", detail.Assignments)
	}
}
