package maestro

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"wakilmesh/internal/protocol"
	"wakilmesh/internal/store"
	"wakilmesh/internal/task"
)

// Review loop service (Task 8). A submitted result automatically
// opens a review round with the quorum its sensitivity requires
// (normal one reviewer, large/sensitive two independent), each
// request sealed to its reviewer alone and naming no other
// reviewer or verdict. Verdicts return to the maestro only and
// apply inside the accept transaction; nothing about a round is
// sent to a reviewer until every seat has recorded, so verdicts
// are independent in fact, not just by agreement. Split verdicts
// wait for the maestro's tie-break; repair is capped at two
// rounds, then the owner decides. The accepted result reaches the
// owner as a persisted summary alert (the maestro chat surface)
// with the result itself in the record.

// ErrKnownStandstill marks a dispatch refusal where declared-
// paused members would fill the missing seats (SMAT): a named,
// announced standstill that must not escalate anywhere — not in
// dispatch, not in the sensitivity-raise top-up.
var ErrKnownStandstill = errors.New("maestro: known standstill (declared review pause)")

// DispatchReview opens/top-ups the round for the task's pending
// result and sends each seated reviewer their sealed request.
// Reviewers empty means auto-select eligible reviewers (role
// reviewer, confirmed for sensitive, never the executor or a past
// assignee; qualified first, then — only for a task marked
// ordinary_fallback at sensitivity normal that has waited the
// fallback threshold — a present unoccupied worker, owner
// decision 2026-12-25); insufficient eligible reviewers is a
// visible alert and error, never a silent quorum drop.
// Re-dispatch is idempotent: seated reviewers get no second copy.
func (s *Service) DispatchReview(ctx context.Context, taskID string, reviewers []string, criteria string) (store.ReviewDetail, error) {
	t, found, err := s.store.GetTask(taskID)
	if err != nil {
		return store.ReviewDetail{}, err
	}
	if !found {
		return store.ReviewDetail{}, fmt.Errorf("%w: %s", store.ErrTaskNotFound, taskID)
	}
	if t.State == store.TaskAwaitingOwnerApproval || t.State == store.TaskPausedOwner ||
		t.OwnerApprovalState == task.OwnerApprovalPending {
		return store.ReviewDetail{}, fmt.Errorf(
			"%w: task %s is %s (approval %s); review dispatch waits for owner approval/resume",
			store.ErrOwnerGate, taskID, t.State, t.OwnerApprovalState)
	}
	if len(reviewers) == 0 {
		eligible, err := s.store.EligibleReviewers(taskID, s.now())
		if err != nil {
			return store.ReviewDetail{}, err
		}
		seated := map[string]bool{}
		rounds, err := s.store.ReviewRounds(taskID)
		if err != nil {
			return store.ReviewDetail{}, err
		}
		if n := len(rounds); n > 0 {
			latest := rounds[n-1]
			if latest.Round.ResultEnvelopeID == t.ResultEnvelopeID &&
				latest.Round.State == store.ReviewOpen {
				for _, a := range latest.Assignments {
					seated[a.Reviewer] = true
				}
			}
		}
		missing := t.Sensitivity.RequiredReviewers() - len(seated)
		for _, name := range eligible {
			if missing <= 0 {
				break
			}
			if !seated[name] {
				reviewers = append(reviewers, name)
				missing--
			}
		}
		if missing > 0 {
			// SMAT known standstill: if declared-paused members
			// would fill the missing seats, the queue is waiting
			// on a pause the member announced itself — no alert,
			// no hourly escalation. The error still names it.
			if paused, perr := s.store.PausedEligibleReviewers(taskID, s.now()); perr == nil && len(paused) >= missing {
				return store.ReviewDetail{}, fmt.Errorf(
					"%w: task %s needs %d reviewers, only %d eligible now; %d eligible reviewer(s) declared a review pause (%s) — no escalation",
					ErrKnownStandstill, taskID, t.Sensitivity.RequiredReviewers(), len(eligible), len(paused), strings.Join(paused, ", "))
			}
			s.raiseAlert(ctx, "review_unassigned:"+t.ID, t.Assignee,
				fmt.Sprintf("task %s (%s, %s) awaits review of %s: needs %d reviewers, only %d eligible (role reviewer, confirmed for sensitive, not the executor; ordinary_fallback=%v — a marked normal task opens to a present unoccupied worker after %s awaiting review)",
					t.ID, t.Title, t.Sensitivity, t.ResultEnvelopeID,
					t.Sensitivity.RequiredReviewers(), len(eligible),
					t.OrdinaryFallback, store.OrdinaryFallbackWait))
			return store.ReviewDetail{}, fmt.Errorf(
				"maestro: task %s needs %d reviewers, only %d eligible",
				taskID, t.Sensitivity.RequiredReviewers(), len(eligible))
		}
	}
	detail, err := s.store.OpenReview(taskID, reviewers, s.cfg.Name, s.now())
	if err != nil {
		return store.ReviewDetail{}, err
	}
	if criteria == "" {
		criteria = reviewCriteria(t)
	}
	result, err := s.resultUnderReview(detail.Round)
	if err != nil {
		return detail, err
	}
	contract, _ := store.EffectiveContract(t)
	payload, err := json.Marshal(task.ReviewRequest{
		ResultRef:   detail.Round.ResultEnvelopeID,
		Criteria:    criteria,
		Sensitivity: detail.Round.Sensitivity,
		Round:       detail.Round.Round,
		Result:      result,
		Contract:    &contract,
	})
	if err != nil {
		return detail, err
	}
	for _, seat := range detail.Assignments {
		if seat.Verdict != "" {
			continue // already recorded; nothing more is sent to them
		}
		if _, _, err := s.sendAsMaestro(ctx, seat.Reviewer, protocol.MessageReviewRequest,
			taskID, protocol.ScopePairwise,
			fmt.Sprintf("review-request:%s:%d:%s", taskID, detail.Round.Round, seat.Reviewer),
			payload, true); err != nil {
			return detail, err
		}
	}
	_, _ = s.store.ClearAlerts("review_unassigned:"+taskID, t.Assignee, s.now())
	return detail, nil
}

// reviewCriteria derives the review bar from the recorded brief:
// the deliverable the executor owed, against the goal.
func reviewCriteria(t store.Task) string {
	assign, err := task.ParseAssign(t.AssignPayload)
	if err != nil {
		return "Judge the result against the task deliverable; accept only on evidence."
	}
	contract, _ := store.EffectiveContract(t)
	kinds := make([]string, len(contract.RequiredEvidence))
	for i, kind := range contract.RequiredEvidence {
		kinds[i] = string(kind)
	}
	return fmt.Sprintf("Deliverable owed: %s\nGoal: %s\nContract context_handle: %s; required verification evidence: %s.\nAccept only if the evidence proves the deliverable; otherwise repair with findings, or reject with findings.",
		assign.Deliverable, assign.Goal, contract.ContextHandle,
		strings.Join(kinds, ", "))
}

// resultUnderReview re-reads the sealed result envelope from the
// durable queue and opens it with the maestro identity. The
// review record itself holds metadata only.
func (s *Service) resultUnderReview(round store.ReviewRound) (task.Result, error) {
	item, found, err := s.store.QueueItemByEnvelope(round.Executor, round.ResultEnvelopeID)
	if err != nil {
		return task.Result{}, err
	}
	if !found {
		return task.Result{}, fmt.Errorf(
			"maestro: result envelope %s for task %s is no longer in the queue; cannot dispatch review",
			round.ResultEnvelopeID, round.TaskID)
	}
	payload, err := item.Envelope.OpenPayload(s.identity)
	if err != nil {
		return task.Result{}, fmt.Errorf("maestro: open result %s: %w", round.ResultEnvelopeID, err)
	}
	return task.ParseResult(payload)
}

// DecideReview records a maestro tie-break or an owner decision
// on note to the maestro, then surfaces the outcome like a verdict outcome.
func (s *Service) DecideReview(ctx context.Context, taskID string, decision task.Verdict, actor, reason string) (store.Task, error) {
	updated, round, err := s.store.DecideReview(taskID, decision, actor, reason, s.now())
	if err != nil {
		return store.Task{}, err
	}
	s.afterReviewDecision(ctx, updated, round)
	return updated, nil
}

// RaiseSensitivity raises a task to sensitive (any member may
// raise; only the owner may lower) and parks it at the owner
// gate: execution/review stops, the assignee is told to stop, and
// the gate alerts immediately. The store widened an open round
// inside the raise transaction — reopening an undecided
// tie-break/note to the maestro that carried an unconfirmed verdict,
// invalidated on record — but top-up dispatch waits for owner
// approval, never decided on the old quorum.
func (s *Service) RaiseSensitivity(ctx context.Context, taskID, actor, reason string) (store.Task, error) {
	return s.RaiseSensitivityWithActions(ctx, taskID, actor, reason, nil)
}

// RaiseSensitivityWithActions carries listed actions the raise
// discovered; a new listed action reopens the gate even after an
// earlier approval (see store.RaiseSensitivityWithActions).
func (s *Service) RaiseSensitivityWithActions(ctx context.Context, taskID, actor, reason string, actions []task.SensitiveAction) (store.Task, error) {
	updated, err := s.store.RaiseSensitivityWithActions(taskID, actor, reason, actions, s.now())
	if err != nil {
		return store.Task{}, err
	}
	if updated.OwnerApprovalState == task.OwnerApprovalPending {
		s.alertApprovalNeeded(ctx, updated)
		if updated.Assignee != "" {
			s.notifyMember(ctx, updated.Assignee, "sensitivity_raised_stop", updated.ID,
				fmt.Sprintf("task %s was raised to sensitive (%s) and parked at the owner gate (approval %s); stop work until owner approval is recorded",
					updated.ID, reason, updated.OwnerApprovalID),
				fmt.Sprintf("task-notice:sensitivity-raised:%s:%s", updated.ID, updated.OwnerApprovalID))
		}
		return updated, nil
	}
	if updated.State == store.TaskAwaitingReview {
		if _, err := s.DispatchReview(ctx, taskID, nil, ""); err != nil {
			s.cfg.Logger.Warn("review top-up after sensitivity raise",
				"task", taskID, "error", err)
			if !errors.Is(err, ErrKnownStandstill) {
				s.raiseAlert(ctx, "review_unassigned:"+updated.ID, updated.Assignee,
					fmt.Sprintf("task %s (%s) raised to sensitive; review round widened but top-up failed: %v",
						updated.ID, updated.Title, err))
			}
		}
		updated, _, err = s.store.GetTask(taskID)
		if err != nil {
			return store.Task{}, err
		}
	}
	return updated, nil
}

// afterReviewOutcome surfaces one applied verdict: partial rounds
// surface nothing to anyone (independence), closed rounds notify
// the executor and, where the owner or maestro must act or know,
// raise the persisted alert that is their surface.
func (s *Service) afterReviewOutcome(ctx context.Context, env protocol.Envelope, outcome *store.TaskOutcome) {
	if outcome.Decline != "" {
		s.raiseAlert(ctx, "review_verdict_refused", s.canonical(env.From),
			fmt.Sprintf("verdict %s from %s for task %s refused (%s); recorded, no transition",
				env.ID, env.From, env.TaskID, outcome.Decline))
		s.notifyMember(ctx, env.From, "review_verdict_refused", env.TaskID,
			fmt.Sprintf("your verdict on task %s was refused (%s); it changed nothing",
				env.TaskID, outcome.Decline),
			"task-notice:"+env.ID+":review_verdict_refused")
		return
	}
	rounds, err := s.store.ReviewRounds(env.TaskID)
	if err != nil || len(rounds) == 0 {
		return
	}
	detail := rounds[len(rounds)-1]
	s.afterReviewDecision(ctx, outcome.Task, detail.Round)
}

// ordinaryFallbackSuffix is the closure-note suffix for alerts
// and notices about a round carrying a fallback seat: the exact
// record wording, so a fallback closure never reads as a
// qualified review. "" for a qualified round.
func (s *Service) ordinaryFallbackSuffix(taskID string, roundID int64) string {
	rounds, err := s.store.ReviewRounds(taskID)
	if err != nil {
		return ""
	}
	for _, detail := range rounds {
		if detail.Round.ID == roundID && detail.HasOrdinaryFallbackSeat() {
			return " — " + store.OrdinaryFallbackClosureNote
		}
	}
	return ""
}

// afterReviewDecision notifies/alerts for a round whose state is
// decided or waiting on a decider. Open rounds notify nobody.
func (s *Service) afterReviewDecision(ctx context.Context, t store.Task, round store.ReviewRound) {
	fallbackSuffix := s.ordinaryFallbackSuffix(t.ID, round.ID)
	switch round.State {
	case store.ReviewOpen:
		// Independence: no word to anyone until the quorum records.
	case store.ReviewAccepted:
		s.raiseAlert(ctx, "task_accepted", t.Assignee, s.acceptedSummary(t, round))
		s.notifyMember(ctx, t.Assignee, "task_accepted", t.ID,
			fmt.Sprintf("task %s result %s accepted after review round %d; it is the recorded winner%s",
				t.ID, round.ResultEnvelopeID, round.Round, fallbackSuffix),
			fmt.Sprintf("task-notice:accepted:%s:%d", t.ID, round.Round))
	case store.ReviewRepair:
		s.notifyMember(ctx, t.Assignee, "task_repair_requested", t.ID,
			fmt.Sprintf("task %s returned for repair (round %d of %d)%s. Findings:\n%s\nResubmit a new task.result when fixed.",
				t.ID, t.RepairRounds, store.MaxRepairRounds, fallbackSuffix, s.findingsText(t.ID, round)),
			fmt.Sprintf("task-notice:repair:%s:%d", t.ID, round.Round))
	case store.ReviewRejected:
		s.raiseAlert(ctx, "review_rejected", t.Assignee,
			fmt.Sprintf("task %s (%s) result %s rejected in review round %d; findings are in the verdict record%s",
				t.ID, t.Title, round.ResultEnvelopeID, round.Round, fallbackSuffix))
		s.notifyMember(ctx, t.Assignee, "task_rejected", t.ID,
			fmt.Sprintf("task %s result %s was rejected in review%s. Findings:\n%s",
				t.ID, round.ResultEnvelopeID, fallbackSuffix, s.findingsText(t.ID, round)),
			fmt.Sprintf("task-notice:rejected:%s:%d", t.ID, round.Round))
	case store.ReviewTieBreak:
		s.raiseAlert(ctx, "review_tie_break", t.Assignee,
			fmt.Sprintf("task %s (%s) split verdicts in review round %d on %s; maestro tie-break needed (review-decide)%s",
				t.ID, t.Title, round.Round, round.ResultEnvelopeID, fallbackSuffix))
	case store.ReviewEscalatedOwner:
		s.raiseAlert(ctx, "review_escalated_owner", t.Assignee,
			fmt.Sprintf("task %s (%s) reached the %d-repair cap and raises it to the owner; result %s awaits the owner's decision (review-decide --actor owner)%s",
				t.ID, t.Title, store.MaxRepairRounds, round.ResultEnvelopeID, fallbackSuffix))
		s.notifyMember(ctx, t.Assignee, "task_escalated_owner", t.ID,
			fmt.Sprintf("task %s reached the repair cap and raises it to the owner; wait for the decision, do not start another repair round",
				t.ID),
			fmt.Sprintf("task-notice:escalated:%s:%d", t.ID, round.Round))
	}
	// A decided round may accept a project step (releasing its
	// dependents) or reject it (blocking them visibly).
	if round.State != store.ReviewOpen {
		s.reconcileProjectForTask(ctx, t.ID)
	}
}

// acceptedSummary is the owner-facing delivery: what won, who
// reviewed it, and how many repair rounds it took. The result
// itself stays available in the record by envelope ID.
func (s *Service) acceptedSummary(t store.Task, round store.ReviewRound) string {
	rounds, _ := s.store.ReviewRounds(t.ID)
	var seats []string
	fallbackNote := ""
	for _, detail := range rounds {
		if detail.Round.ID == round.ID {
			fallbackNote = detail.OrdinaryFallbackNote()
		}
		for _, seat := range detail.Assignments {
			if seat.Verdict != "" {
				label := fmt.Sprintf("round %d %s=%s",
					detail.Round.Round, seat.Reviewer, seat.Verdict)
				if seat.OrdinaryFallback {
					label += " (ordinary fallback)"
				}
				seats = append(seats, label)
			}
		}
	}
	summary := fmt.Sprintf("task %s (%s) accepted: result %s by %s, sensitivity %s, %d repair round(s), verdicts [%s]",
		t.ID, t.Title, round.ResultEnvelopeID, t.Assignee, t.Sensitivity,
		t.RepairRounds, strings.Join(seats, "; "))
	if fallbackNote != "" {
		summary += " — " + fallbackNote
	}
	if round.DecidedBy != "" {
		summary += fmt.Sprintf(", decided by %s (%s)", round.DecidedBy, round.Decision)
	}
	if result, err := s.resultUnderReview(round); err == nil {
		outcome := result.Outcome
		if runes := []rune(outcome); len(runes) > 500 {
			outcome = string(runes[:500]) + "…"
		}
		summary += "\noutcome: " + outcome
	}
	return summary
}

// findingsText collects the recorded verdicts' reasons/findings
// for the executor, re-read from the sealed verdict envelopes.
func (s *Service) findingsText(taskID string, round store.ReviewRound) string {
	rounds, err := s.store.ReviewRounds(taskID)
	if err != nil {
		return "(findings unavailable; ask the maestro)"
	}
	var lines []string
	for _, detail := range rounds {
		if detail.Round.ID != round.ID {
			continue
		}
		for _, seat := range detail.Assignments {
			if seat.VerdictEnvelopeID == "" {
				continue
			}
			item, found, err := s.store.QueueItemByEnvelope(seat.Reviewer, seat.VerdictEnvelopeID)
			if err != nil || !found {
				continue
			}
			payload, err := item.Envelope.OpenPayload(s.identity)
			if err != nil {
				continue
			}
			verdict, err := task.ParseReviewVerdict(payload)
			if err != nil {
				continue
			}
			lines = append(lines, fmt.Sprintf("- %s (%s): %s", seat.Reviewer, verdict.Verdict, verdict.Reason))
			for _, finding := range verdict.Findings {
				lines = append(lines, "  * "+finding)
			}
		}
	}
	if len(lines) == 0 && round.DecidedBy != "" {
		return fmt.Sprintf("(decided by %s; see the review record)", round.DecidedBy)
	}
	return strings.Join(lines, "\n")
}

// ReplaceReviewer swaps an unrecorded seat (vanished/revoked
// reviewer) and sends the new seat their sealed request. The
// replaced reviewer is told nothing about the round.
func (s *Service) ReplaceReviewer(ctx context.Context, taskID, old, new, reason string) (store.ReviewDetail, error) {
	if _, err := s.store.ReplaceReviewer(taskID, old, new, s.cfg.Name, reason, s.now()); err != nil {
		return store.ReviewDetail{}, err
	}
	return s.DispatchReview(ctx, taskID, []string{new}, "")
}

// OwnerExceptionClose closes a structurally unreviewable pending
// result by the owner's recorded exception (accept/reject only;
// the store does not accept when a quorum is structurally available, when
// a decidable round exists, or when a verdict is already
// recorded). The executor is notified, the stale review_unassigned
// alert is cleared, and a fresh owner alert records the exception
// with its basis — the owner sees the close on the alert surface
// and acknowledges it like any other summary.
func (s *Service) OwnerExceptionClose(ctx context.Context, taskID string, decision task.Verdict, reason string) (store.Task, error) {
	updated, detail, err := s.store.OwnerExceptionClose(taskID, decision, reason, s.now())
	if err != nil {
		return store.Task{}, err
	}
	_, _ = s.store.ClearAlerts("review_unassigned:"+updated.ID, updated.Assignee, s.now())
	verb := "accepted"
	kind := "task_accepted"
	if decision == task.VerdictReject {
		verb = "rejected"
		kind = "task_rejected"
	}
	alertDetail := fmt.Sprintf("task %s (%s) %s by owner exception close: result %s, %d structurally eligible reviewers for a quorum of %d, round state before %s; reason: %s",
		updated.ID, updated.Title, verb, detail.ResultEnvelopeID,
		detail.EligibleReviewers, detail.RequiredReviewers,
		detail.RoundStateBefore, reason)
	if detail.OrdinaryFallback {
		alertDetail += " — " + store.OrdinaryFallbackClosureNote
	}
	if decision == task.VerdictAccept {
		// The accepted output reaches the owner on this alert too,
		// exactly as a quorum acceptance's summary does.
		alertDetail += "\n" + s.acceptedSummary(updated, store.ReviewRound{
			TaskID: updated.ID, Round: detail.Round,
			ResultEnvelopeID: detail.ResultEnvelopeID,
			Executor:         updated.Assignee,
			Decision:         decision, DecidedBy: "owner",
		})
	}
	s.raiseAlert(ctx, "review_owner_exception_closed:"+updated.ID, updated.Assignee, alertDetail)
	if updated.Assignee != "" {
		s.notifyMember(ctx, updated.Assignee, kind, updated.ID,
			fmt.Sprintf("task %s result %s was %s by the owner's recorded exception close (no structurally eligible reviewer quorum: %d eligible, %d required). Reason: %s",
				updated.ID, detail.ResultEnvelopeID, verb,
				detail.EligibleReviewers, detail.RequiredReviewers, reason),
			fmt.Sprintf("task-notice:owner-exception-close:%s:%s", updated.ID, detail.ResultEnvelopeID))
	}
	s.reconcileProjectForTask(ctx, updated.ID)
	return updated, nil
}

// ClaimReviewSeat handles a member's review.claim (SMAT, owner
// order 2026-12-28): the claimer asks for an open seat on the
// task. The claim grants nothing by itself — the seat is given
// only when the claimer is eligible (role, sensitivity,
// no-self-review, not paused, unoccupied — the store's
// eligibility, unchanged) and a quorum seat is actually
// missing; the sealed review.request then goes to the claimer
// through the normal dispatch. A claim on a full round, an
// ineligible claimer, or a task not awaiting review is answered
// with a notice naming the reason and changes nothing. Owner
// gates refuse exactly as dispatch does.
func (s *Service) ClaimReviewSeat(ctx context.Context, claimer, taskID string) {
	claimer = s.canonical(claimer)
	refuse := func(reason string) {
		s.notifyMember(ctx, claimer, "review_claim_refused", taskID,
			fmt.Sprintf("your review claim on task %s was not seated: %s", taskID, reason),
			"task-notice:review-claim-refused:"+taskID+":"+claimer)
	}
	t, found, err := s.store.GetTask(taskID)
	if err != nil || !found {
		refuse("task not found")
		return
	}
	if t.State != store.TaskAwaitingReview || t.ResultEnvelopeID == "" {
		refuse(fmt.Sprintf("task is %s, no result awaiting review", t.State))
		return
	}
	eligible, err := s.store.EligibleReviewers(taskID, s.now())
	if err != nil {
		refuse(err.Error())
		return
	}
	claimerEligible := false
	for _, name := range eligible {
		if name == claimer {
			claimerEligible = true
		}
	}
	if !claimerEligible {
		refuse("you are not eligible for a seat on this task (role, sensitivity, self-review, declared pause, or occupation)")
		return
	}
	seated := 0
	if rounds, err := s.store.ReviewRounds(taskID); err == nil && len(rounds) > 0 {
		latest := rounds[len(rounds)-1]
		if latest.Round.ResultEnvelopeID == t.ResultEnvelopeID && latest.Round.State == store.ReviewOpen {
			for _, a := range latest.Assignments {
				if a.Reviewer == claimer {
					refuse("you already hold a seat on this round")
					return
				}
				seated++
			}
		}
	}
	if seated >= t.Sensitivity.RequiredReviewers() {
		refuse("the review quorum is already seated")
		return
	}
	if _, err := s.DispatchReview(ctx, taskID, []string{claimer}, ""); err != nil {
		refuse(err.Error())
		return
	}
	s.notifyMember(ctx, claimer, "review_claim_seated", taskID,
		fmt.Sprintf("your review claim on task %s was seated; the sealed review.request follows", taskID),
		"task-notice:review-claim-seated:"+taskID+":"+claimer)
}

// DispatchAwaitingReviews re-offers every awaiting-review task
// to auto-selection. It runs when a member declares resume
// (SMAT): seats that stood still behind the pause fill without
// the maestro polling. Known standstills and structural gaps
// are the dispatch path's own reporting; failures here only log.
func (s *Service) DispatchAwaitingReviews(ctx context.Context) {
	tasks, err := s.store.ListTasks(store.TaskAwaitingReview)
	if err != nil {
		s.cfg.Logger.Warn("resume review sweep", "error", err)
		return
	}
	for _, t := range tasks {
		if _, err := s.DispatchReview(ctx, t.ID, nil, ""); err != nil {
			s.cfg.Logger.Debug("resume review sweep", "task", t.ID, "error", err)
		}
	}
}
