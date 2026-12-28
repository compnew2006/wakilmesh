package store

import (
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"wakilmesh/internal/protocol"
	"wakilmesh/internal/task"
)

// Review loop (Task 8). The maestro store is the record: a round
// opens per submitted result with a quorum by sensitivity (normal
// one reviewer, large/sensitive two independent), verdicts apply
// inside the envelope accept transaction, and the outcome —
// accept, repair (max MaxRepairRounds, then owner note to the maestro),
// reject, or maestro tie-break on a split — is one audited
// transition. Independence is structural: requests are sealed to
// each reviewer alone naming no other reviewer, verdicts travel
// reviewer → maestro only, and nothing is sent to a reviewer about
// a round until every seat has recorded. No self-review: the
// executor and every past assignee who actually delivered a
// result are ineligible seats and their verdicts are not accepted
// on record, even after a role change. A past assignee who never
// delivered anything (declined, timed out, reassigned away —
// owner order 2026-12-28) may review another member's result:
// they authored nothing under review. SMAT (same order): members
// claim open seats themselves (review.claim) and declare their
// own review pause/resume on the heartbeat; a paused member
// takes no new seat. Owner gates are untouched by both.
const MaxRepairRounds = 2

// Ordinary review fallback (owner decision 2026-12-25), narrow
// by design: a task explicitly marked ordinary_fallback (see
// Task.OrdinaryFallback) at sensitivity normal whose result has
// waited OrdinaryFallbackWait in awaiting_review may be reviewed
// by a present, unoccupied worker when no qualified reviewer is
// available. Code review and every unmarked, large, or sensitive
// task keep the reviewer-only rule unchanged, however long they
// wait. Qualified reviewers stay eligible immediately and are
// always listed (hence auto-selected) before fallback workers.
const (
	OrdinaryFallbackWait = 2 * time.Hour
	// OrdinaryFallbackSeenWithin is the presence "present"
	// window (maestro presence.go: seen within
	// Config.TaskAvailableSeenWithin, default 15m). The store
	// has no service config, so the fallback rule pins the
	// documented default; a member unseen past it is not
	// present enough to take a fallback seat.
	OrdinaryFallbackSeenWithin = 15 * time.Minute
	// OrdinaryFallbackClosureNote is the exact record wording
	// for a round closed on a fallback seat: review detail,
	// audit detail, and the closure alert all carry it, so a
	// fallback closure never reads as a qualified review.
	OrdinaryFallbackClosureNote = "closed without a qualified reviewer (ordinary fallback)"
)

// Review round states.
const (
	ReviewOpen           = "open"
	ReviewTieBreak       = "tie_break"
	ReviewAccepted       = "accepted"
	ReviewRepair         = "repair"
	ReviewRejected       = "rejected"
	ReviewEscalatedOwner = "escalated_owner"
)

// ReviewRound is one review of one submitted result.
type ReviewRound struct {
	ID               int64
	TaskID           string
	Round            int
	ResultEnvelopeID string
	Executor         string
	Sensitivity      task.Sensitivity
	Required         int
	State            string
	Decision         task.Verdict // tie-break / owner decision, "" otherwise
	DecidedBy        string
	CreatedAt        time.Time
	ClosedAt         *time.Time
}

// ReviewAssignment is one quorum seat: who was asked, and the
// verdict they recorded (metadata only; findings stay sealed in
// the verdict envelope).
type ReviewAssignment struct {
	RoundID           int64
	Reviewer          string
	RequestedAt       time.Time
	Verdict           task.Verdict
	VerdictEnvelopeID string
	VerdictAt         *time.Time
	// OrdinaryFallback marks a seat taken by a non-reviewer
	// under the ordinary fallback rule (owner decision
	// 2026-12-25), recorded at seating so the closure record
	// can say the round closed without a qualified reviewer.
	OrdinaryFallback bool
}

// ReviewDetail is a round with its seats.
type ReviewDetail struct {
	Round       ReviewRound
	Assignments []ReviewAssignment
}

// HasOrdinaryFallbackSeat reports whether any seat in the round
// was taken under the ordinary fallback rule.
func (d ReviewDetail) HasOrdinaryFallbackSeat() bool {
	for _, seat := range d.Assignments {
		if seat.OrdinaryFallback {
			return true
		}
	}
	return false
}

// OrdinaryFallbackNote is the closure wording for a round with
// a fallback seat, "" for a qualified round.
func (d ReviewDetail) OrdinaryFallbackNote() string {
	if d.HasOrdinaryFallbackSeat() {
		return OrdinaryFallbackClosureNote
	}
	return ""
}

const reviewRoundColumns = `id, task_id, round, result_envelope_id, executor,
	sensitivity, required, state, decision, decided_by, created_at, closed_at`

func scanReviewRound(row interface{ Scan(...any) error }) (ReviewRound, error) {
	var r ReviewRound
	var created int64
	var closed sql.NullInt64
	err := row.Scan(&r.ID, &r.TaskID, &r.Round, &r.ResultEnvelopeID, &r.Executor,
		&r.Sensitivity, &r.Required, &r.State, &r.Decision, &r.DecidedBy,
		&created, &closed)
	if err != nil {
		return ReviewRound{}, err
	}
	r.CreatedAt = fromNanos(created)
	r.ClosedAt = nullNanos(closed)
	return r, nil
}

func assignmentsTx(tx *sql.Tx, roundID int64) ([]ReviewAssignment, error) {
	rows, err := tx.Query(
		`SELECT round_id, reviewer, requested_at, verdict, verdict_envelope_id, verdict_at,
			ordinary_fallback
		 FROM review_assignments WHERE round_id = ? ORDER BY reviewer`, roundID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ReviewAssignment
	for rows.Next() {
		var a ReviewAssignment
		var requested int64
		var verdictAt sql.NullInt64
		var ordinaryFallback int
		if err := rows.Scan(&a.RoundID, &a.Reviewer, &requested, &a.Verdict,
			&a.VerdictEnvelopeID, &verdictAt, &ordinaryFallback); err != nil {
			return nil, err
		}
		a.RequestedAt = fromNanos(requested)
		a.VerdictAt = nullNanos(verdictAt)
		a.OrdinaryFallback = ordinaryFallback != 0
		out = append(out, a)
	}
	return out, rows.Err()
}

func latestRoundTx(tx *sql.Tx, taskID string) (ReviewRound, bool, error) {
	r, err := scanReviewRound(tx.QueryRow(
		`SELECT `+reviewRoundColumns+` FROM review_rounds
		 WHERE task_id = ? ORDER BY round DESC LIMIT 1`, taskID))
	if errors.Is(err, sql.ErrNoRows) {
		return ReviewRound{}, false, nil
	}
	if err != nil {
		return ReviewRound{}, false, err
	}
	return r, true, nil
}

// eligibleReviewerTx checks one seat and reports whether the
// seat would be an ordinary-fallback seat. Qualified path: on
// the roster, unrevoked, current role reviewer,
// fingerprint-confirmed for sensitive work, eligible
// immediately. Fallback path (owner decision 2026-12-25): a
// worker — never the maestro — is eligible only when every
// narrow condition holds: the task is explicitly marked
// ordinary_fallback, sensitivity is normal, the result has
// waited OrdinaryFallbackWait in awaiting_review (from
// AwaitingReviewSince, or UpdatedAt as the documented stand-in
// on pre-v18 rows), the member was seen within the presence
// present window, and the member carries no load — no occupying
// task (occupyingTaskForTx, the load condition) and no other
// unrecorded review seat. Either path: never the executor or a
// past assignee — a role change after executing grants no right
// to review that work.
// deliveredResultTx reports whether name ever delivered a result
// envelope for the task, in any disposition (pending review,
// late, returned, rejected): authorship is what bars review, not
// having once held the assignment.
func deliveredResultTx(tx *sql.Tx, taskID, name string) (bool, error) {
	var n int
	err := tx.QueryRow(
		`SELECT COUNT(*) FROM task_results WHERE task_id = ? AND from_member = ?`,
		taskID, name).Scan(&n)
	return n > 0, err
}

// selfReviewBarredTx is the no-self-review bar: the current
// assignee (the executor of the pending result) always, and a
// past assignee only when they actually delivered a result for
// this task. A past assignee who delivered nothing is not
// barred (owner order 2026-12-28).
func selfReviewBarredTx(tx *sql.Tx, t Task, name string) (bool, error) {
	if name == t.Assignee {
		return true, nil
	}
	if !containsName(t.PastAssignees, name) {
		return false, nil
	}
	return deliveredResultTx(tx, t.ID, name)
}

func eligibleReviewerTx(tx *sql.Tx, t Task, name string, now time.Time) (bool, error) {
	return eligibleReviewerModeTx(tx, t, name, now, false)
}

// eligibleReviewerModeTx is eligibleReviewerTx with one mode
// switch: ignorePause answers "would be eligible if not paused"
// for the known-standstill check, never for seating.
func eligibleReviewerModeTx(tx *sql.Tx, t Task, name string, now time.Time, ignorePause bool) (bool, error) {
	barred, err := selfReviewBarredTx(tx, t, name)
	if err != nil {
		return false, err
	}
	if barred {
		return false, fmt.Errorf("store: %q executed task %s and cannot review it (no self-review)", name, t.ID)
	}
	member, ok, err := getMemberTx(tx, name)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, fmt.Errorf("%w: %s", protocol.ErrUnknownMember, name)
	}
	if member.Revoked {
		return false, fmt.Errorf("%w: %s", protocol.ErrRevokedMember, name)
	}
	if member.ReviewPaused && !ignorePause {
		return false, fmt.Errorf("store: reviewer %q declared a review pause (SMAT); no new seat until they resume", name)
	}
	fallback := false
	switch member.CurrentRole {
	case protocol.RoleReviewer:
		if t.Sensitivity == task.SensitivitySensitive && !member.Confirmed {
			return false, fmt.Errorf("store: sensitive review cannot go to unconfirmed member %q", name)
		}
		if t.Sensitivity == task.SensitivitySensitive && !protocol.SkillAllowsSensitive(member.SkillVersion) {
			return false, fmt.Errorf("%w: reviewer %q announced %q, sensitive review needs %s",
				ErrStaleSkill, name, member.SkillVersion, protocol.MinSensitiveSkillVersion)
		}
	case protocol.RoleWorker:
		if err := ordinaryFallbackEligible(t, member, now); err != nil {
			return false, err
		}
		fallback = true
	default:
		return false, fmt.Errorf("store: %q current role is %q, not reviewer", name, member.CurrentRole)
	}
	if busyID, busy, err := occupyingTaskForTx(tx, name, t.ID); err != nil {
		return false, err
	} else if busy {
		return false, fmt.Errorf("store: reviewer %q is occupied by task %s", name, busyID)
	}
	if fallback {
		// Low load also means one fallback seat at a time: an
		// unrecorded seat on another task's open round is work
		// in hand, exactly like an occupying task.
		var seatTask string
		err := tx.QueryRow(
			`SELECT r.task_id FROM review_assignments a
			 JOIN review_rounds r ON r.id = a.round_id
			 WHERE a.reviewer = ? AND a.verdict = ''
			   AND r.state IN (?, ?) AND r.task_id != ?
			 LIMIT 1`,
			name, ReviewOpen, ReviewTieBreak, t.ID).Scan(&seatTask)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		if err == nil {
			return false, fmt.Errorf(
				"store: ordinary fallback reviewer %q already holds an unrecorded review seat on task %s",
				name, seatTask)
		}
	}
	return fallback, nil
}

// ordinaryFallbackEligible checks the task/member conditions of
// the fallback rule (load is checked by the caller, shared with
// the qualified path). Every refusal names the failed condition
// so a declined seat is explainable from the error alone.
func ordinaryFallbackEligible(t Task, member Member, now time.Time) error {
	if !t.OrdinaryFallback {
		return fmt.Errorf(
			"store: %q current role is %q, not reviewer, and task %s is not marked ordinary_fallback",
			member.Name, member.CurrentRole, t.ID)
	}
	if t.Sensitivity != task.SensitivityNormal {
		return fmt.Errorf(
			"store: ordinary fallback review is only for sensitivity normal, task %s is %s",
			t.ID, t.Sensitivity)
	}
	if t.State != TaskAwaitingReview {
		return fmt.Errorf(
			"store: ordinary fallback review needs task %s awaiting_review, it is %s",
			t.ID, t.State)
	}
	since := t.UpdatedAt // pre-v18 stand-in, documented on the field
	if t.AwaitingReviewSince != nil {
		since = *t.AwaitingReviewSince
	}
	if eligibleAt := since.Add(OrdinaryFallbackWait); now.Before(eligibleAt) {
		return fmt.Errorf(
			"store: ordinary fallback review of task %s opens at %s (%s in awaiting_review), not yet",
			t.ID, eligibleAt.UTC().Format(time.RFC3339), OrdinaryFallbackWait)
	}
	if member.LastSeenAt == nil || now.Sub(*member.LastSeenAt) > OrdinaryFallbackSeenWithin {
		return fmt.Errorf(
			"store: ordinary fallback reviewer %q is not present (last seen outside %s)",
			member.Name, OrdinaryFallbackSeenWithin)
	}
	return nil
}

// SetOrdinaryFallback marks or unmarks one task as ordinary work
// for the fallback review rule, audited with actor and reason.
// Marking is refused for non-normal sensitivity and for closed
// tasks: the mark is an explicit classification, never a
// title guess, and unmarking is always allowed on live work so
// a mistaken mark can be withdrawn before it is used.
func (s *Store) SetOrdinaryFallback(taskID string, enabled bool, actor, reason string, now time.Time) (Task, error) {
	if err := requireNow(now); err != nil {
		return Task{}, err
	}
	if strings.TrimSpace(actor) == "" || strings.TrimSpace(reason) == "" || len(reason) > 512 {
		return Task{}, fmt.Errorf("store: ordinary fallback mark requires actor and a reason of at most 512 bytes")
	}
	var updated Task
	err := s.withTxAudited(func(tx *sql.Tx) error {
		t, found, err := getTaskTx(tx, taskID)
		if err != nil {
			return err
		}
		if !found {
			return &rejection{fmt.Errorf("%w: %s", ErrTaskNotFound, taskID)}
		}
		updated = t
		switch t.State {
		case TaskAccepted, TaskRejected, TaskCancelled, TaskOutcomeResolved:
			return &rejection{fmt.Errorf("%w: task %s is %s, classification is closed",
				ErrTaskTransition, taskID, t.State)}
		}
		if enabled && t.Sensitivity != task.SensitivityNormal {
			return &rejection{fmt.Errorf(
				"store: ordinary_fallback is only for sensitivity normal work, task %s is %s",
				taskID, t.Sensitivity)}
		}
		was := t.OrdinaryFallback
		t.OrdinaryFallback = enabled
		if err := updateTaskTx(tx, t, now); err != nil {
			return err
		}
		updated = t
		_, err = appendAuditTx(tx, actor, "task.ordinary_fallback", taskID,
			map[string]any{"enabled": enabled, "was": was, "reason": reason,
				"sensitivity": string(t.Sensitivity), "state": string(t.State)}, now)
		return err
	})
	return updated, err
}

// confirmedReviewerTx reports whether the named seat holder's
// fingerprint is owner-confirmed. A seat whose member record is
// gone counts as unconfirmed: sensitive work never rides on a
// fingerprint nobody confirmed.
func confirmedReviewerTx(tx *sql.Tx, name string) (bool, error) {
	member, ok, err := getMemberTx(tx, name)
	if err != nil {
		return false, err
	}
	return ok && member.Confirmed && protocol.SkillAllowsSensitive(member.SkillVersion), nil
}

// sensitiveIneligibleSeatsTx names the seats ineligible the
// moment a round turns sensitive, however eligible they were
// when seated: holders who are not fingerprint-confirmed, and
// ordinary-fallback seats (a fallback seat is only ever
// eligible for marked normal work, confirmed or not).
func sensitiveIneligibleSeatsTx(tx *sql.Tx, assignments []ReviewAssignment) ([]string, error) {
	var names []string
	for _, a := range assignments {
		if a.OrdinaryFallback {
			names = append(names, a.Reviewer)
			continue
		}
		confirmed, err := confirmedReviewerTx(tx, a.Reviewer)
		if err != nil {
			return nil, err
		}
		if !confirmed {
			names = append(names, a.Reviewer)
		}
	}
	return names, nil
}

// EligibleReviewers lists who may take a seat for the task's
// pending result at now: qualified reviewers first (eligible
// immediately), then ordinary-fallback workers (only once the
// marked normal task has waited OrdinaryFallbackWait), each
// group most recently seen first, then name. Auto-selection
// therefore never prefers a fallback seat over a qualified one.
func (s *Store) EligibleReviewers(taskID string, now time.Time) ([]string, error) {
	names, _, err := s.reviewSeatCandidates(taskID, now)
	return names, err
}

// PausedEligibleReviewers lists members who would be eligible
// for a seat if they had not declared a review pause. It exists
// so dispatch can tell a known standstill (seats waiting on a
// declared pause — no hourly escalation) from a structural gap
// (nobody eligible at all — alert). Never used for seating.
func (s *Store) PausedEligibleReviewers(taskID string, now time.Time) ([]string, error) {
	_, paused, err := s.reviewSeatCandidates(taskID, now)
	return paused, err
}

func (s *Store) reviewSeatCandidates(taskID string, now time.Time) ([]string, []string, error) {
	if err := requireNow(now); err != nil {
		return nil, nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var names, pausedNames []string
	err := s.withTxLocked(func(tx *sql.Tx) error {
		names, pausedNames = nil, nil // busy retry reruns fn after rollback
		t, found, err := getTaskTx(tx, taskID)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: %s", ErrTaskNotFound, taskID)
		}
		rows, err := tx.Query(`SELECT ` + memberColumns + ` FROM members ORDER BY name`)
		if err != nil {
			return err
		}
		var members []Member
		for rows.Next() {
			member, err := scanMember(rows)
			if err != nil {
				rows.Close()
				return err
			}
			members = append(members, member)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		type candidate struct {
			name     string
			lastSeen time.Time
			fallback bool
		}
		var eligible []candidate
		for _, member := range members {
			fallback, err := eligibleReviewerTx(tx, t, member.Name, now)
			if err != nil {
				if member.ReviewPaused {
					if _, perr := eligibleReviewerModeTx(tx, t, member.Name, now, true); perr == nil {
						pausedNames = append(pausedNames, member.Name)
					}
				}
				continue
			}
			seen := member.JoinedAt
			if member.LastSeenAt != nil {
				seen = *member.LastSeenAt
			}
			eligible = append(eligible, candidate{member.Name, seen, fallback})
		}
		sort.Slice(eligible, func(i, j int) bool {
			if eligible[i].fallback != eligible[j].fallback {
				return !eligible[i].fallback // qualified first
			}
			if !eligible[i].lastSeen.Equal(eligible[j].lastSeen) {
				return eligible[i].lastSeen.After(eligible[j].lastSeen)
			}
			return eligible[i].name < eligible[j].name
		})
		for _, c := range eligible {
			names = append(names, c.name)
		}
		return nil
	})
	return names, pausedNames, err
}

// OpenReview opens (or tops up) the review round for the task's
// pending result. The quorum is fixed by the task's recorded
// sensitivity — opening with fewer or more seats than required is
// not accepted, never a silent quorum drop. Re-opening an open round
// with its existing seats is an idempotent retry; after a
// sensitivity raise widened the quorum (inside the raise
// transaction), naming the additional reviewer tops the round up.
// A sensitive round holding an unrecorded unconfirmed seat does not accept
// dispatch/top-up until that seat is replaced. The maestro service
// sends the sealed requests; this record is what makes the seats
// durable first.
func (s *Store) OpenReview(taskID string, reviewers []string, actor string, now time.Time) (ReviewDetail, error) {
	if err := requireNow(now); err != nil {
		return ReviewDetail{}, err
	}
	if strings.TrimSpace(actor) == "" {
		return ReviewDetail{}, fmt.Errorf("store: review actor is required")
	}
	var detail ReviewDetail
	err := s.withTxAudited(func(tx *sql.Tx) error {
		detail = ReviewDetail{} // busy retry reruns fn
		t, found, err := getTaskTx(tx, taskID)
		if err != nil {
			return err
		}
		if !found {
			return &rejection{fmt.Errorf("%w: %s", ErrTaskNotFound, taskID)}
		}
		if t.State != TaskAwaitingReview || t.ResultEnvelopeID == "" {
			return &rejection{fmt.Errorf("%w: task %s is %s, no result awaiting review",
				ErrTaskTransition, taskID, t.State)}
		}
		if t.OwnerApprovalState == task.OwnerApprovalPending {
			return &rejection{fmt.Errorf(
				"%w: task %s awaits owner approval %s; review waits for the gate",
				ErrOwnerGate, taskID, t.OwnerApprovalID)}
		}
		required := t.Sensitivity.RequiredReviewers()
		round, exists, err := latestRoundTx(tx, taskID)
		if err != nil {
			return err
		}
		if exists && round.ResultEnvelopeID == t.ResultEnvelopeID &&
			(round.State == ReviewOpen || round.State == ReviewTieBreak) {
			// Existing round for this result: top up seats if the
			// quorum widened (sensitivity raise), else idempotent.
			assignments, err := assignmentsTx(tx, round.ID)
			if err != nil {
				return err
			}
			seated := map[string]bool{}
			for _, a := range assignments {
				seated[a.Reviewer] = true
			}
			if round.Required != required || round.Sensitivity != t.Sensitivity {
				round.Required = required
				round.Sensitivity = t.Sensitivity
				if _, err := tx.Exec(
					`UPDATE review_rounds SET required = ?, sensitivity = ? WHERE id = ?`,
					required, t.Sensitivity, round.ID); err != nil {
					return err
				}
			}
			if t.Sensitivity == task.SensitivitySensitive {
				// A seat taken under a lower classification by an
				// unconfirmed reviewer does not become eligible by
				// the raise: decline dispatch/top-up until the seat
				// is replaced (review-replace-seat), so no sensitive
				// request is (re)sent to them. Recorded verdicts are
				// the raise transaction's to invalidate, not this
				// check's.
				for _, a := range assignments {
					if a.Verdict != "" {
						continue
					}
					confirmed, err := confirmedReviewerTx(tx, a.Reviewer)
					if err != nil {
						return err
					}
					if !confirmed || a.OrdinaryFallback {
						return &rejection{fmt.Errorf(
							"store: task %s sensitive review seat %q is not an eligible qualified reviewer (unconfirmed or ordinary fallback); replace the seat before dispatch",
							taskID, a.Reviewer)}
					}
				}
			}
			for _, name := range reviewers {
				if seated[name] {
					continue
				}
				if len(assignments) >= required {
					return &rejection{fmt.Errorf(
						"store: task %s review quorum is %d, seat for %q would exceed it",
						taskID, required, name)}
				}
				fallback, err := eligibleReviewerTx(tx, t, name, now)
				if err != nil {
					return &rejection{err}
				}
				if _, err := tx.Exec(
					`INSERT INTO review_assignments (round_id, reviewer, requested_at, ordinary_fallback)
					 VALUES (?, ?, ?, ?)`, round.ID, name, nanos(now), boolInt(fallback)); err != nil {
					return err
				}
				seated[name] = true
				assignments = append(assignments, ReviewAssignment{
					RoundID: round.ID, Reviewer: name, RequestedAt: now.UTC(),
					OrdinaryFallback: fallback})
				if _, err := appendAuditTx(tx, actor, "review.seat_added", taskID,
					map[string]any{"round": round.Round, "reviewer": name,
						"required": required, "ordinary_fallback": fallback}, now); err != nil {
					return err
				}
			}
			if len(assignments) != required {
				return &rejection{fmt.Errorf(
					"store: task %s (%s) needs %d reviewers, %d seated",
					taskID, t.Sensitivity, required, len(assignments))}
			}
			detail = ReviewDetail{Round: round, Assignments: assignments}
			return nil
		}
		if len(reviewers) != required {
			return &rejection{fmt.Errorf(
				"store: task %s (%s) needs exactly %d reviewers, got %d",
				taskID, t.Sensitivity, required, len(reviewers))}
		}
		seen := map[string]bool{}
		fallbackSeats := map[string]bool{}
		for _, name := range reviewers {
			if seen[name] {
				return &rejection{fmt.Errorf("store: reviewer %q named twice for task %s", name, taskID)}
			}
			seen[name] = true
			fallback, err := eligibleReviewerTx(tx, t, name, now)
			if err != nil {
				return &rejection{err}
			}
			fallbackSeats[name] = fallback
		}
		nextRound := 1
		if exists {
			nextRound = round.Round + 1
		}
		res, err := tx.Exec(
			`INSERT INTO review_rounds
			 (task_id, round, result_envelope_id, executor, sensitivity, required, state, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			taskID, nextRound, t.ResultEnvelopeID, t.Assignee, t.Sensitivity,
			required, ReviewOpen, nanos(now))
		if err != nil {
			return err
		}
		roundID, err := res.LastInsertId()
		if err != nil {
			return err
		}
		detail.Round = ReviewRound{
			ID: roundID, TaskID: taskID, Round: nextRound,
			ResultEnvelopeID: t.ResultEnvelopeID, Executor: t.Assignee,
			Sensitivity: t.Sensitivity, Required: required,
			State: ReviewOpen, CreatedAt: now.UTC(),
		}
		var fallbackNames []string
		for _, name := range reviewers {
			if _, err := tx.Exec(
				`INSERT INTO review_assignments (round_id, reviewer, requested_at, ordinary_fallback)
				 VALUES (?, ?, ?, ?)`, roundID, name, nanos(now),
				boolInt(fallbackSeats[name])); err != nil {
				return err
			}
			if fallbackSeats[name] {
				fallbackNames = append(fallbackNames, name)
			}
			detail.Assignments = append(detail.Assignments, ReviewAssignment{
				RoundID: roundID, Reviewer: name, RequestedAt: now.UTC(),
				OrdinaryFallback: fallbackSeats[name]})
		}
		_, err = appendAuditTx(tx, actor, "review.opened", taskID,
			map[string]any{"round": nextRound, "result_envelope_id": t.ResultEnvelopeID,
				"sensitivity": string(t.Sensitivity), "required": required,
				"reviewers":                   strings.Join(reviewers, ","),
				"ordinary_fallback_reviewers": strings.Join(fallbackNames, ",")}, now)
		return err
	})
	return detail, err
}

// ReviewRounds returns every round for a task with its seats,
// oldest first — the review history behind task-show and the
// owner summary.
func (s *Store) ReviewRounds(taskID string) ([]ReviewDetail, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var details []ReviewDetail
	err := s.withTxLocked(func(tx *sql.Tx) error {
		details = nil // busy retry reruns fn after rollback
		rows, err := tx.Query(
			`SELECT `+reviewRoundColumns+` FROM review_rounds
			 WHERE task_id = ? ORDER BY round`, taskID)
		if err != nil {
			return err
		}
		var rounds []ReviewRound
		for rows.Next() {
			round, err := scanReviewRound(rows)
			if err != nil {
				rows.Close()
				return err
			}
			rounds = append(rounds, round)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, round := range rounds {
			assignments, err := assignmentsTx(tx, round.ID)
			if err != nil {
				return err
			}
			details = append(details, ReviewDetail{Round: round, Assignments: assignments})
		}
		return nil
	})
	return details, err
}

// OpenReviewSeat is one review seat still owed a verdict: the
// task, who holds the seat, and when they were asked.
type OpenReviewSeat struct {
	TaskID      string
	Reviewer    string
	RequestedAt time.Time
}

// OpenReviewSeats lists every seat with no verdict recorded in a
// task's latest round while that round is still open or in
// tie-break — the reviewers currently occupied by review work, for
// the team board (ADR-0016). A recorded verdict ends the seat's
// occupation even while the round waits on others or the maestro.
func (s *Store) OpenReviewSeats() ([]OpenReviewSeat, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(
		`SELECT r.task_id, a.reviewer, a.requested_at
		 FROM review_assignments a
		 JOIN review_rounds r ON r.id = a.round_id
		 WHERE r.state IN (?, ?) AND a.verdict = ''
		   AND r.round = (SELECT MAX(round) FROM review_rounds WHERE task_id = r.task_id)
		 ORDER BY a.reviewer, r.task_id`,
		ReviewOpen, ReviewTieBreak)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var seats []OpenReviewSeat
	for rows.Next() {
		var seat OpenReviewSeat
		var requested int64
		if err := rows.Scan(&seat.TaskID, &seat.Reviewer, &requested); err != nil {
			return nil, err
		}
		seat.RequestedAt = fromNanos(requested)
		seats = append(seats, seat)
	}
	return seats, rows.Err()
}

// RaiseSensitivity raises a task's classification to sensitive
// (ADR-0006: any member may raise, only the owner may lower —
// lowering is not implemented here and no caller may fake it).
// The recorded sensitivity is authoritative for the review quorum
// from this point, so an open round widens inside this same
// transaction — required and sensitivity move with the task, and
// no verdict can decide the round before the widened quorum is
// seated and recorded, even if no second seat can be found yet
// (the top-up that follows is dispatch, not the widening).
// Seats held by unconfirmed-fingerprint reviewers (eligible under
// normal/large, never under sensitive) are named in the audit:
// their unrecorded seat must be replaced before dispatch and
// their verdict is not accepted, and a verdict they already recorded
// under the lower classification is invalidated here on record —
// it never counts toward a sensitive decision, and clearing it
// leaves the seat replaceable instead of deadlocking the round.
// An undecided round already past quorum — tie_break awaiting the
// maestro, or noted to the maestro, to the owner at the repair cap — is
// handled the same way inside this transaction: its sensitivity
// updates with the task, an unconfirmed verdict is invalidated on
// record, and the round reopens (task back to awaiting_review) so
// the seat is replaced and two confirmed verdicts complete it; no
// tie-break or owner decision can ride on the unconfirmed
// verdict. A tie-break/note to the maestro whose seats are all confirmed
// keeps its state — only its recorded sensitivity moves.
// Re-raising an already-sensitive task is idempotent, except that
// it reconciles an undecided round a pre-fix raise left behind.
func (s *Store) RaiseSensitivity(taskID, actor, reason string, now time.Time) (Task, error) {
	return s.RaiseSensitivityWithActions(taskID, actor, reason, nil, now)
}

// RaiseSensitivityWithActions is RaiseSensitivity carrying listed
// sensitive actions the raise discovered. A NEW listed action was
// never covered by an earlier owner approval, so the gate reopens
// and execution stops even on an approved task; re-raising only
// already-approved actions is idempotent.
func (s *Store) RaiseSensitivityWithActions(taskID, actor, reason string, actions []task.SensitiveAction, now time.Time) (Task, error) {
	if err := requireNow(now); err != nil {
		return Task{}, err
	}
	if strings.TrimSpace(actor) == "" || strings.TrimSpace(reason) == "" || len(reason) > 512 {
		return Task{}, fmt.Errorf("store: sensitivity raise requires actor and a reason of at most 512 bytes")
	}
	normalized, err := task.NormalizeSensitiveActions(actions)
	if err != nil {
		return Task{}, fmt.Errorf("store: sensitivity raise: %w", err)
	}
	actions = normalized
	var updated Task
	err = s.withTxAudited(func(tx *sql.Tx) error {
		t, found, err := getTaskTx(tx, taskID)
		if err != nil {
			return err
		}
		if !found {
			return &rejection{fmt.Errorf("%w: %s", ErrTaskNotFound, taskID)}
		}
		updated = t
		switch t.State {
		case TaskAccepted, TaskRejected, TaskCancelled, TaskOutcomeResolved:
			return &rejection{fmt.Errorf("%w: task %s is %s, classification is closed",
				ErrTaskTransition, taskID, t.State)}
		}
		from := t.Sensitivity
		already := from == task.SensitivitySensitive
		added := addedSensitiveActions(t.SensitiveActions, actions)
		t.SensitiveActions = mergeSensitiveActions(t.SensitiveActions, actions)
		t.Sensitivity = task.SensitivitySensitive
		// Raising sensitivity parks execution/review at the
		// owner gate in the same transaction (Task 9): the
		// widened review does not dispatch and no verdict
		// applies until the owner approves the now-sensitive
		// work. Already-approved sensitive work stays approved
		// only when the raise adds no new listed action — a new
		// action was never approved, so the gate reopens (and a
		// pending gate is replaced so its categories name the new
		// action too); a task already paused keeps its pause
		// source.
		if len(added) > 0 ||
			(t.OwnerApprovalState != task.OwnerApprovalPending &&
				t.OwnerApprovalState != task.OwnerApprovalApproved) {
			req, err := createApprovalTx(tx, ApprovalKindTaskSensitive, t.ID, t.ID, "",
				t.SensitiveActions, "sensitivity raised: "+reason, actor, now)
			if err != nil {
				return err
			}
			t.OwnerApprovalState = task.OwnerApprovalPending
			t.OwnerApprovalID = req.ID
			gateTaskTx(&t)
		}
		if err := updateTaskTx(tx, t, now); err != nil {
			return err
		}
		updated = t
		detail := map[string]any{"from": string(from),
			"to": string(task.SensitivitySensitive), "reason": reason,
			"approval_id": t.OwnerApprovalID, "state": string(t.State),
			"sensitive_actions": sensitiveActionNames(t.SensitiveActions),
			"added_actions":     sensitiveActionNames(added)}
		round, exists, err := latestRoundTx(tx, taskID)
		if err != nil {
			return err
		}
		reconciled := false
		undecided := round.State == ReviewOpen || round.State == ReviewTieBreak ||
			round.State == ReviewEscalatedOwner
		if exists && undecided &&
			round.ResultEnvelopeID == t.ResultEnvelopeID {
			required := task.SensitivitySensitive.RequiredReviewers()
			if round.Required > required {
				required = round.Required
			}
			assignments, err := assignmentsTx(tx, round.ID)
			if err != nil {
				return err
			}
			unconfirmed, err := sensitiveIneligibleSeatsTx(tx, assignments)
			if err != nil {
				return err
			}
			for _, a := range assignments {
				if a.Verdict == "" || !containsName(unconfirmed, a.Reviewer) {
					continue
				}
				if _, err := tx.Exec(
					`UPDATE review_assignments
					 SET verdict = '', verdict_envelope_id = '', verdict_at = NULL
					 WHERE round_id = ? AND reviewer = ?`,
					round.ID, a.Reviewer); err != nil {
					return err
				}
				if _, err := appendAuditTx(tx, actor, "review.verdict_invalidated", taskID,
					map[string]any{"round": round.Round, "reviewer": a.Reviewer,
						"verdict": string(a.Verdict), "envelope_id": a.VerdictEnvelopeID,
						"reason": "seat ineligible under sensitive after sensitivity raise (unconfirmed fingerprint or ordinary fallback)"}, now); err != nil {
					return err
				}
				reconciled = true
			}
			detail["round"] = round.Round
			detail["required"] = required
			detail["seated"] = len(assignments)
			if len(unconfirmed) > 0 {
				detail["unconfirmed_seats"] = strings.Join(unconfirmed, ",")
			}
			// Past quorum with an unconfirmed seat, the round
			// cannot stay decidable: reopen it in this same
			// transaction (decision fields cleared, task back to
			// awaiting_review) so the invalidated seat is
			// replaced and the quorum completes on confirmed
			// verdicts only. All-confirmed rounds keep their
			// tie-break/note to the maestro; only sensitivity moves.
			if round.State != ReviewOpen && len(unconfirmed) > 0 {
				fromState := round.State
				if _, err := tx.Exec(
					`UPDATE review_rounds
					 SET required = ?, sensitivity = ?, state = ?,
					     decision = '', decided_by = '', closed_at = NULL
					 WHERE id = ?`,
					required, task.SensitivitySensitive, ReviewOpen, round.ID); err != nil {
					return err
				}
				if t.State == TaskAwaitingOwnerApproval || t.State == TaskPausedOwner {
					t.PausedFrom = TaskAwaitingReview
				} else {
					t.State = TaskAwaitingReview
				}
				if err := updateTaskTx(tx, t, now); err != nil {
					return err
				}
				updated = t
				if _, err := appendAuditTx(tx, actor, "review.round_reopened", taskID,
					map[string]any{"round": round.Round, "from_state": fromState,
						"unconfirmed_seats": strings.Join(unconfirmed, ","),
						"reason":            "seat ineligible under sensitive after sensitivity raise (unconfirmed fingerprint or ordinary fallback)"}, now); err != nil {
					return err
				}
				detail["reopened"] = true
				detail["from_state"] = fromState
				reconciled = true
			} else if round.Required != required ||
				round.Sensitivity != task.SensitivitySensitive {
				if _, err := tx.Exec(
					`UPDATE review_rounds SET required = ?, sensitivity = ? WHERE id = ?`,
					required, task.SensitivitySensitive, round.ID); err != nil {
					return err
				}
				reconciled = true
			}
		}
		if already && t.OwnerApprovalState != task.OwnerApprovalPending {
			if reconciled {
				_, err = appendAuditTx(tx, actor, "review.round_widened", taskID, detail, now)
				return err
			}
			return nil // already sensitive and approved, nothing to reconcile
		}
		_, err = appendAuditTx(tx, actor, "task.sensitivity_raised", taskID, detail, now)
		return err
	})
	return updated, err
}

// applyVerdictTx records one review.verdict inside the accept
// transaction. Refusals (self-review, unassigned, wrong round or
// result, duplicate seat verdict, closed round) are audited and
// change nothing; the envelope still lands in the maestro inbox.
func applyVerdictTx(tx *sql.Tx, t Task, found bool, env protocol.Envelope, event TaskEvent, now time.Time, outcome TaskOutcome) (TaskOutcome, error) {
	outcome.Verdict = event.Verdict
	outcome.Round = event.Round
	if found {
		outcome.Task = t
	}
	decline := func(code string) (TaskOutcome, error) {
		outcome.Decline = code
		_, err := appendAuditTx(tx, env.From, "review.verdict_refused", env.TaskID,
			map[string]any{"envelope_id": env.ID, "reason": code,
				"verdict": string(event.Verdict), "round": event.Round,
				"result_ref": event.ResultRef, "state": string(t.State)}, now)
		return outcome, err
	}
	if !found {
		return decline("unknown_task")
	}
	barred, err := selfReviewBarredTx(tx, t, env.From)
	if err != nil {
		return outcome, err
	}
	if barred {
		return decline("self_review")
	}
	if code := gateDeclineCode(t); code != "" {
		return decline(code)
	}
	if t.OwnerApprovalState == task.OwnerApprovalPending {
		return decline("owner_approval_pending")
	}
	round, exists, err := latestRoundTx(tx, t.ID)
	if err != nil {
		return outcome, err
	}
	if !exists || round.State != ReviewOpen {
		return decline("round_closed")
	}
	if event.Round != round.Round || event.ResultRef != round.ResultEnvelopeID {
		return decline("wrong_round")
	}
	assignments, err := assignmentsTx(tx, round.ID)
	if err != nil {
		return outcome, err
	}
	var seat *ReviewAssignment
	for i := range assignments {
		if assignments[i].Reviewer == env.From {
			seat = &assignments[i]
		}
	}
	if seat == nil {
		return decline("not_assigned_reviewer")
	}
	if seat.Verdict != "" {
		return decline("duplicate_verdict")
	}
	if seat.OrdinaryFallback &&
		(t.Sensitivity != task.SensitivityNormal || !t.OrdinaryFallback) {
		// The fallback basis is gone — sensitivity raised, or
		// the ordinary mark withdrawn after seating. The
		// verdict is refused on record and the seat stays
		// replaceable; it never counts outside marked normal
		// work.
		return decline("ordinary_fallback_ineligible")
	}
	if t.Sensitivity == task.SensitivitySensitive ||
		round.Sensitivity == task.SensitivitySensitive {
		// Seated under a lower classification is not eligibility
		// under sensitive: an unconfirmed reviewer's verdict is
		// refused on record and the seat stays unrecorded, hence
		// replaceable, instead of counting toward the decision.
		confirmed, err := confirmedReviewerTx(tx, env.From)
		if err != nil {
			return outcome, err
		}
		if !confirmed {
			return decline("unconfirmed_reviewer")
		}
	}
	if _, err := tx.Exec(
		`UPDATE review_assignments SET verdict = ?, verdict_envelope_id = ?, verdict_at = ?
		 WHERE round_id = ? AND reviewer = ?`,
		string(event.Verdict), env.ID, nanos(now), round.ID, env.From); err != nil {
		return outcome, err
	}
	seat.Verdict = event.Verdict
	seat.VerdictEnvelopeID = env.ID
	findingCodes := make([]string, len(event.FindingCodes))
	for i, code := range event.FindingCodes {
		findingCodes[i] = string(code)
	}
	if _, err := appendAuditTx(tx, env.From, "review.verdict", t.ID,
		map[string]any{"envelope_id": env.ID, "round": round.Round,
			"verdict": string(event.Verdict), "result_ref": event.ResultRef,
			"finding_codes":     findingCodes,
			"ordinary_fallback": seat.OrdinaryFallback}, now); err != nil {
		return outcome, err
	}
	recorded := 0
	verdicts := map[task.Verdict]int{}
	for _, a := range assignments {
		if a.Verdict != "" {
			recorded++
			verdicts[a.Verdict]++
		}
	}
	if round.Sensitivity == task.SensitivitySensitive {
		// Defense in depth for a round widened before this guard
		// existed: a recorded verdict from an unconfirmed seat
		// never completes a sensitive quorum. The round stays
		// open until a re-raise invalidates that verdict and the
		// seat is replaced.
		unconfirmed, err := sensitiveIneligibleSeatsTx(tx, assignments)
		if err != nil {
			return outcome, err
		}
		for _, a := range assignments {
			if a.Verdict != "" && containsName(unconfirmed, a.Reviewer) {
				recorded--
			}
		}
	}
	if recorded < round.Required {
		outcome.ReviewState = ReviewOpen
		outcome.Task = t
		return outcome, nil
	}
	// Quorum complete. Unanimous decides; a split is the maestro's
	// tie-break, never a silent majority.
	var decision task.Verdict
	for v, n := range verdicts {
		if n == round.Required {
			decision = v
		}
	}
	if decision == "" {
		round.State = ReviewTieBreak
		if err := updateRoundTx(tx, round, now, false); err != nil {
			return outcome, err
		}
		t.State = TaskAwaitingTieBreak
		if err := updateTaskTx(tx, t, now); err != nil {
			return outcome, err
		}
		outcome.ReviewState = ReviewTieBreak
		outcome.Task = t
		_, err := appendAuditTx(tx, "maestro", "review.tie_break_needed", t.ID,
			map[string]any{"round": round.Round, "result_ref": round.ResultEnvelopeID}, now)
		return outcome, err
	}
	state, err := applyReviewDecisionTx(tx, &t, &round, decision, "reviewers", now, false)
	if err != nil {
		return outcome, err
	}
	outcome.ReviewState = state
	outcome.Task = t
	return outcome, nil
}

func updateRoundTx(tx *sql.Tx, round ReviewRound, now time.Time, closed bool) error {
	var closedAt any
	if closed {
		closedAt = nanos(now)
	}
	_, err := tx.Exec(
		`UPDATE review_rounds SET state = ?, decision = ?, decided_by = ?, closed_at = ?
		 WHERE id = ?`,
		round.State, string(round.Decision), round.DecidedBy, closedAt, round.ID)
	return err
}

// applyReviewDecisionTx applies a decided outcome (unanimous
// verdicts, maestro tie-break, or owner decision) to task, round,
// and result disposition in the caller's transaction. A repair
// decision at the cap raises it to the owner instead — unless the
// owner themselves ordered it (ownerOverride), the one explicit
// exception, recorded as such.
// ordinaryFallbackAuditTx reports whether the round carries a
// fallback seat, with the closure note wording when it does —
// every closure audit entry carries both, so the record never
// reads as a qualified review.
func ordinaryFallbackAuditTx(tx *sql.Tx, roundID int64) (bool, string, error) {
	assignments, err := assignmentsTx(tx, roundID)
	if err != nil {
		return false, "", err
	}
	for _, seat := range assignments {
		if seat.OrdinaryFallback {
			return true, OrdinaryFallbackClosureNote, nil
		}
	}
	return false, "", nil
}

func applyReviewDecisionTx(tx *sql.Tx, t *Task, round *ReviewRound, decision task.Verdict, decidedBy string, now time.Time, ownerOverride bool) (string, error) {
	fallback, fallbackNote, err := ordinaryFallbackAuditTx(tx, round.ID)
	if err != nil {
		return "", err
	}
	switch decision {
	case task.VerdictAccept:
		round.State = ReviewAccepted
		t.State = TaskAccepted
		t.AcceptedResultEnvelopeID = round.ResultEnvelopeID
		if _, err := tx.Exec(
			`UPDATE task_results SET disposition = ? WHERE envelope_id = ?`,
			ResultAccepted, round.ResultEnvelopeID); err != nil {
			return "", err
		}
		if err := updateRoundTx(tx, *round, now, true); err != nil {
			return "", err
		}
		if err := updateTaskTx(tx, *t, now); err != nil {
			return "", err
		}
		if _, err := appendAuditTx(tx, decidedBy, "review.accepted", t.ID,
			map[string]any{"round": round.Round, "result_envelope_id": round.ResultEnvelopeID,
				"repair_rounds": t.RepairRounds, "ordinary_fallback": fallback,
				"note": fallbackNote}, now); err != nil {
			return "", err
		}
		_, err := appendAuditTx(tx, decidedBy, "task.result_accepted", t.ID,
			map[string]any{"envelope_id": round.ResultEnvelopeID, "assignee": t.Assignee,
				"ordinary_fallback": fallback, "note": fallbackNote}, now)
		return ReviewAccepted, err
	case task.VerdictReject:
		round.State = ReviewRejected
		t.State = TaskRejected
		if _, err := tx.Exec(
			`UPDATE task_results SET disposition = ? WHERE envelope_id = ?`,
			ResultReviewRejected, round.ResultEnvelopeID); err != nil {
			return "", err
		}
		if err := updateRoundTx(tx, *round, now, true); err != nil {
			return "", err
		}
		if err := updateTaskTx(tx, *t, now); err != nil {
			return "", err
		}
		_, err := appendAuditTx(tx, decidedBy, "review.rejected", t.ID,
			map[string]any{"round": round.Round, "result_envelope_id": round.ResultEnvelopeID,
				"ordinary_fallback": fallback, "note": fallbackNote}, now)
		return ReviewRejected, err
	case task.VerdictRepair:
		if t.RepairRounds >= MaxRepairRounds && !ownerOverride {
			round.State = ReviewEscalatedOwner
			t.State = TaskEscalatedOwner
			if err := updateRoundTx(tx, *round, now, false); err != nil {
				return "", err
			}
			if err := updateTaskTx(tx, *t, now); err != nil {
				return "", err
			}
			_, err := appendAuditTx(tx, decidedBy, "review.escalated_owner", t.ID,
				map[string]any{"round": round.Round,
					"result_envelope_id": round.ResultEnvelopeID,
					"repair_rounds":      t.RepairRounds,
					"ordinary_fallback":  fallback, "note": fallbackNote}, now)
			return ReviewEscalatedOwner, err
		}
		t.RepairRounds++
		round.State = ReviewRepair
		t.State = TaskRepair
		progressAt := now.UTC()
		t.LastProgressAt = &progressAt
		if _, err := tx.Exec(
			`UPDATE task_results SET disposition = ? WHERE envelope_id = ?`,
			ResultRepairRequested, round.ResultEnvelopeID); err != nil {
			return "", err
		}
		t.ResultEnvelopeID = ""
		if err := updateRoundTx(tx, *round, now, true); err != nil {
			return "", err
		}
		if err := updateTaskTx(tx, *t, now); err != nil {
			return "", err
		}
		_, err := appendAuditTx(tx, decidedBy, "review.repair", t.ID,
			map[string]any{"round": round.Round, "repair_rounds": t.RepairRounds,
				"owner_override":    ownerOverride,
				"ordinary_fallback": fallback, "note": fallbackNote}, now)
		return ReviewRepair, err
	}
	return "", fmt.Errorf("store: unknown review decision %q", decision)
}

// DecideReview records the maestro's tie-break on a split round,
// or the owner's decision on a repair-cap note to the maestro. The maestro
// cannot decide an owner note to the maestro, and a maestro repair at the
// cap raises it instead of ordering a third round; an owner repair
// is the one explicit cap exception. A sensitive round carrying a
// recorded verdict from an unconfirmed-fingerprint seat is never
// decidable here — the raise transaction invalidates such a
// verdict and reopens the round, and this guard is the defense in
// depth for a record that predates that handling: re-raising
// sensitivity reconciles it, deciding on it does not happen.
func (s *Store) DecideReview(taskID string, decision task.Verdict, actor, reason string, now time.Time) (Task, ReviewRound, error) {
	if err := requireNow(now); err != nil {
		return Task{}, ReviewRound{}, err
	}
	if !decision.Valid() {
		return Task{}, ReviewRound{}, fmt.Errorf("store: unknown review decision %q", decision)
	}
	if actor != "maestro" && actor != "owner" {
		return Task{}, ReviewRound{}, fmt.Errorf("store: review decision actor must be maestro or owner, got %q", actor)
	}
	if strings.TrimSpace(reason) == "" || len(reason) > 512 {
		return Task{}, ReviewRound{}, fmt.Errorf("store: review decision requires a reason of at most 512 bytes")
	}
	var updated Task
	var round ReviewRound
	err := s.withTxAudited(func(tx *sql.Tx) error {
		t, found, err := getTaskTx(tx, taskID)
		if err != nil {
			return err
		}
		if !found {
			return &rejection{fmt.Errorf("%w: %s", ErrTaskNotFound, taskID)}
		}
		updated = t
		r, exists, err := latestRoundTx(tx, taskID)
		if err != nil {
			return err
		}
		if !exists {
			return &rejection{fmt.Errorf("%w: task %s has no review round", ErrTaskTransition, taskID)}
		}
		round = r
		switch {
		case r.State == ReviewTieBreak && t.State == TaskAwaitingTieBreak:
			// Maestro tie-break (owner may also decide).
		case r.State == ReviewEscalatedOwner && t.State == TaskEscalatedOwner:
			if actor != "owner" {
				return &rejection{fmt.Errorf(
					"%w: task %s is raised to the owner; only the owner decides",
					ErrTaskTransition, taskID)}
			}
		default:
			return &rejection{fmt.Errorf("%w: task %s round %d is %s, nothing to decide",
				ErrTaskTransition, taskID, r.Round, r.State)}
		}
		if t.Sensitivity == task.SensitivitySensitive ||
			r.Sensitivity == task.SensitivitySensitive {
			assignments, err := assignmentsTx(tx, r.ID)
			if err != nil {
				return err
			}
			unconfirmed, err := sensitiveIneligibleSeatsTx(tx, assignments)
			if err != nil {
				return err
			}
			for _, a := range assignments {
				if a.Verdict != "" && containsName(unconfirmed, a.Reviewer) {
					return &rejection{fmt.Errorf(
						"%w: task %s sensitive round %d carries a verdict from unconfirmed reviewer %q; re-raise sensitivity to invalidate it and reopen the round",
						ErrTaskTransition, taskID, r.Round, a.Reviewer)}
				}
			}
		}
		r.Decision = decision
		r.DecidedBy = actor
		fallback, fallbackNote, err := ordinaryFallbackAuditTx(tx, r.ID)
		if err != nil {
			return err
		}
		if _, err := appendAuditTx(tx, actor, "review.decided", taskID,
			map[string]any{"round": r.Round, "decision": string(decision),
				"reason": reason, "from_state": r.State,
				"ordinary_fallback": fallback, "note": fallbackNote}, now); err != nil {
			return err
		}
		if _, err := applyReviewDecisionTx(tx, &t, &r, decision, actor, now, actor == "owner"); err != nil {
			return err
		}
		updated = t
		round = r
		return nil
	})
	return updated, round, err
}

// ReplaceReviewer swaps one unrecorded seat for another eligible
// reviewer — the recovery when a seated reviewer vanishes or is
// revoked before recording, so a round cannot deadlock on an
// empty seat. A seat with a recorded verdict never moves: the
// verdict stands and independence is already spent. The maestro
// service sends the new seat their request afterwards.
func (s *Store) ReplaceReviewer(taskID, old, new string, actor, reason string, now time.Time) (ReviewDetail, error) {
	if err := requireNow(now); err != nil {
		return ReviewDetail{}, err
	}
	if strings.TrimSpace(actor) == "" || strings.TrimSpace(reason) == "" || len(reason) > 512 {
		return ReviewDetail{}, fmt.Errorf("store: seat replacement requires actor and a reason of at most 512 bytes")
	}
	var detail ReviewDetail
	err := s.withTxAudited(func(tx *sql.Tx) error {
		t, found, err := getTaskTx(tx, taskID)
		if err != nil {
			return err
		}
		if !found {
			return &rejection{fmt.Errorf("%w: %s", ErrTaskNotFound, taskID)}
		}
		round, exists, err := latestRoundTx(tx, taskID)
		if err != nil {
			return err
		}
		if !exists || round.State != ReviewOpen || t.State != TaskAwaitingReview {
			return &rejection{fmt.Errorf("%w: task %s has no open review round", ErrTaskTransition, taskID)}
		}
		assignments, err := assignmentsTx(tx, round.ID)
		if err != nil {
			return err
		}
		var seat *ReviewAssignment
		for i := range assignments {
			if assignments[i].Reviewer == old {
				seat = &assignments[i]
			}
			if assignments[i].Reviewer == new {
				return &rejection{fmt.Errorf("store: %q already holds a seat on task %s", new, taskID)}
			}
		}
		if seat == nil {
			return &rejection{fmt.Errorf("store: %q holds no seat on task %s", old, taskID)}
		}
		if seat.Verdict != "" {
			return &rejection{fmt.Errorf("%w: seat %q already recorded a verdict on task %s",
				ErrTaskTransition, old, taskID)}
		}
		fallback, err := eligibleReviewerTx(tx, t, new, now)
		if err != nil {
			return &rejection{err}
		}
		// In-place seat swap: the assignment row is never deleted
		// (append-only trigger); the audit entry below is the
		// history of who held the seat before. The fallback mark
		// moves with the seat holder, never inherited.
		if _, err := tx.Exec(
			`UPDATE review_assignments
			 SET reviewer = ?, requested_at = ?, ordinary_fallback = ?
			 WHERE round_id = ? AND reviewer = ?`,
			new, nanos(now), boolInt(fallback), round.ID, old); err != nil {
			return err
		}
		if _, err := appendAuditTx(tx, actor, "review.seat_replaced", taskID,
			map[string]any{"round": round.Round, "from": old, "to": new,
				"reason": reason, "ordinary_fallback": fallback}, now); err != nil {
			return err
		}
		assignments, err = assignmentsTx(tx, round.ID)
		if err != nil {
			return err
		}
		detail = ReviewDetail{Round: round, Assignments: assignments}
		return nil
	})
	return detail, err
}

// OwnerExceptionCloseDetail reports the structural facts the
// owner-exception close was judged on, so the service surface can
// alert/notify with the same numbers the audit record carries.
type OwnerExceptionCloseDetail struct {
	Decision          task.Verdict
	Reason            string
	EligibleReviewers int
	RequiredReviewers int
	Round             int    // 0 when no round existed for the pending result
	RoundStateBefore  string // "none" or ReviewOpen
	ResultEnvelopeID  string
	// OrdinaryFallback reports the open round being closed
	// carried a fallback seat, so the alert carries the
	// closure note wording too.
	OrdinaryFallback bool
}

// structurallyEligibleReviewersTx counts reviewers who could take
// a seat for t's pending result on structural grounds alone:
// current role reviewer, unrevoked, never the executor or a past
// assignee who delivered a result, and — for sensitive work —
// fingerprint-confirmed with
// a skill version at or above the sensitive floor. Temporary
// occupation by another task is deliberately ignored: a busy
// reviewer is still part of an available quorum that will free
// up, so their busyness must never let an owner exception go around
// a quorum that structurally exists.
func structurallyEligibleReviewersTx(tx *sql.Tx, t Task) (int, error) {
	rows, err := tx.Query(`SELECT ` + memberColumns + ` FROM members ORDER BY name`)
	if err != nil {
		return 0, err
	}
	var members []Member
	for rows.Next() {
		member, err := scanMember(rows)
		if err != nil {
			rows.Close()
			return 0, err
		}
		members = append(members, member)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	count := 0
	for _, member := range members {
		barred, err := selfReviewBarredTx(tx, t, member.Name)
		if err != nil {
			return 0, err
		}
		if barred {
			continue
		}
		if member.Revoked || member.CurrentRole != protocol.RoleReviewer {
			continue
		}
		if t.Sensitivity == task.SensitivitySensitive &&
			(!member.Confirmed || !protocol.SkillAllowsSensitive(member.SkillVersion)) {
			continue
		}
		count++
	}
	return count, nil
}

// OwnerExceptionClose is the owner's recorded exception for a
// result that structurally cannot be reviewed: the task awaits
// review with a pending result, no decidable round exists
// (tie-break/noted to the maestro rounds are not accepted and directed to
// DecideReview), no open round carries a recorded verdict, and
// the structurally eligible reviewers (see
// structurallyEligibleReviewersTx — temporary occupation ignored)
// number fewer than the required quorum. When a quorum is
// structurally available the close is not accepted outright: this
// path exists for a missing quorum, never as a shortcut around
// one. Only accept/reject are allowed — repair would order work
// no reviewer judged — and a recorded reason is mandatory. An
// open round with no verdicts is closed by the owner's decision;
// with no round, no round is fabricated. The full basis
// (decision, reason, eligible count, quorum, round state) is
// audited in the same transaction as the transition.
func (s *Store) OwnerExceptionClose(taskID string, decision task.Verdict, reason string, now time.Time) (Task, OwnerExceptionCloseDetail, error) {
	if err := requireNow(now); err != nil {
		return Task{}, OwnerExceptionCloseDetail{}, err
	}
	if decision != task.VerdictAccept && decision != task.VerdictReject {
		return Task{}, OwnerExceptionCloseDetail{}, fmt.Errorf(
			"store: owner exception close decision must be accept or reject, got %q (repair is not an owner exception)", decision)
	}
	if strings.TrimSpace(reason) == "" || len(reason) > 512 {
		return Task{}, OwnerExceptionCloseDetail{}, fmt.Errorf(
			"store: owner exception close requires a recorded reason of at most 512 bytes")
	}
	var updated Task
	detail := OwnerExceptionCloseDetail{Decision: decision, Reason: reason, RoundStateBefore: "none"}
	err := s.withTxAudited(func(tx *sql.Tx) error {
		t, found, err := getTaskTx(tx, taskID)
		if err != nil {
			return err
		}
		if !found {
			return &rejection{fmt.Errorf("%w: %s", ErrTaskNotFound, taskID)}
		}
		updated = t
		round, exists, err := latestRoundTx(tx, taskID)
		if err != nil {
			return err
		}
		// A decidable round is DecideReview's, whatever the task
		// state says: check it before the awaiting_review gate so
		// the decline names the right path.
		if exists && (round.State == ReviewTieBreak || round.State == ReviewEscalatedOwner) {
			return &rejection{fmt.Errorf(
				"%w: task %s round %d is %s and decidable; use review-decide, not the owner exception close",
				ErrTaskTransition, taskID, round.Round, round.State)}
		}
		if t.State != TaskAwaitingReview || t.ResultEnvelopeID == "" {
			return &rejection{fmt.Errorf("%w: task %s is %s, no result awaiting review",
				ErrTaskTransition, taskID, t.State)}
		}
		if t.OwnerApprovalState == task.OwnerApprovalPending {
			return &rejection{fmt.Errorf(
				"%w: task %s awaits owner approval %s; the owner exception close does not go around the gate",
				ErrOwnerGate, taskID, t.OwnerApprovalID)}
		}
		var disposition string
		err = tx.QueryRow(
			`SELECT disposition FROM task_results WHERE envelope_id = ?`,
			t.ResultEnvelopeID).Scan(&disposition)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && disposition != ResultPendingReview) {
			return &rejection{fmt.Errorf(
				"%w: task %s result %s is not pending review (disposition %q)",
				ErrTaskTransition, taskID, t.ResultEnvelopeID, disposition)}
		}
		if err != nil {
			return err
		}
		detail.ResultEnvelopeID = t.ResultEnvelopeID
		required := t.Sensitivity.RequiredReviewers()
		var openRound *ReviewRound
		if exists {
			switch {
			case round.ResultEnvelopeID != t.ResultEnvelopeID &&
				round.State == ReviewOpen:
				return &rejection{fmt.Errorf(
					"%w: task %s round %d is open for a different result %s; resolve that round first",
					ErrTaskTransition, taskID, round.Round, round.ResultEnvelopeID)}
			case round.ResultEnvelopeID == t.ResultEnvelopeID &&
				round.State == ReviewOpen:
				assignments, err := assignmentsTx(tx, round.ID)
				if err != nil {
					return err
				}
				for _, a := range assignments {
					if a.Verdict != "" {
						return &rejection{fmt.Errorf(
							"%w: task %s round %d already carries a recorded verdict from %q; the owner exception close never overrides a recorded verdict",
							ErrTaskTransition, taskID, round.Round, a.Reviewer)}
					}
					if a.OrdinaryFallback {
						detail.OrdinaryFallback = true
					}
				}
				r := round
				openRound = &r
				detail.Round = round.Round
				detail.RoundStateBefore = round.State
				if round.Required > required {
					required = round.Required
				}
			case round.ResultEnvelopeID == t.ResultEnvelopeID:
				return &rejection{fmt.Errorf(
					"%w: task %s round %d is %s for the pending result, nothing for the owner exception to close",
					ErrTaskTransition, taskID, round.Round, round.State)}
			}
		}
		eligible, err := structurallyEligibleReviewersTx(tx, t)
		if err != nil {
			return err
		}
		detail.EligibleReviewers = eligible
		detail.RequiredReviewers = required
		if eligible >= required {
			return &rejection{fmt.Errorf(
				"%w: task %s has %d structurally eligible reviewers for a quorum of %d; the quorum is available, use review-open, not the owner exception close",
				ErrTaskTransition, taskID, eligible, required)}
		}
		if _, err := appendAuditTx(tx, "owner", "review.owner_exception_close", taskID,
			map[string]any{
				"decision": string(decision), "reason": reason,
				"result_envelope_id": t.ResultEnvelopeID,
				"eligible_reviewers": eligible,
				"required_reviewers": required,
				"round":              detail.Round,
				"round_state_before": detail.RoundStateBefore,
				"sensitivity":        string(t.Sensitivity),
				"executor":           t.Assignee,
				"ordinary_fallback":  detail.OrdinaryFallback,
			}, now); err != nil {
			return err
		}
		if openRound != nil {
			openRound.Decision = decision
			openRound.DecidedBy = "owner"
			if _, err := applyReviewDecisionTx(tx, &t, openRound, decision, "owner", now, true); err != nil {
				return err
			}
			updated = t
			return nil
		}
		// No round existed: apply the outcome directly, fabricating
		// no review round that never sat.
		if decision == task.VerdictAccept {
			t.State = TaskAccepted
			t.AcceptedResultEnvelopeID = t.ResultEnvelopeID
			if _, err := tx.Exec(
				`UPDATE task_results SET disposition = ? WHERE envelope_id = ?`,
				ResultAccepted, t.ResultEnvelopeID); err != nil {
				return err
			}
			if err := updateTaskTx(tx, t, now); err != nil {
				return err
			}
			if _, err := appendAuditTx(tx, "owner", "task.result_accepted", t.ID,
				map[string]any{"envelope_id": t.ResultEnvelopeID, "assignee": t.Assignee,
					"owner_exception": true}, now); err != nil {
				return err
			}
		} else {
			t.State = TaskRejected
			if _, err := tx.Exec(
				`UPDATE task_results SET disposition = ? WHERE envelope_id = ?`,
				ResultReviewRejected, t.ResultEnvelopeID); err != nil {
				return err
			}
			if err := updateTaskTx(tx, t, now); err != nil {
				return err
			}
		}
		updated = t
		return nil
	})
	return updated, detail, err
}
