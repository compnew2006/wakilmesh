# ADR-0021: SMAT review self-claim, self-declared pause, past-assignee fix

Date: 2026-12-28. Owner decision 2026-12-28, after a simulation
on the real review queue (64 awaiting review, 22 with no
eligible reviewer at all, 985 coordination alerts in 24 hours).

## Context

Two structural defects, measured on the live queue:

- **Past-assignee exclusion.** A member who once held a task's
  assignment — declined, accept-timed-out, reassigned away under
  the one-hour rule, never delivering anything — was barred from
  reviewing the result another member later delivered. 22 of 64
  queued results had no eligible reviewer for exactly this
  reason, and 69% of new code results fell into the same hole.
- **Central coordination cost.** The maestro assigned seats and
  escalated hourly on seats standing still behind a member's
  agreed pause, because the pause existed only as an agreement,
  not as a declaration the system could see: 456
  `review_unassigned` + 529 reassignment escalations in one day.

## Decision

- **Authorship bars review, not assignment history.** The
  no-self-review bar is: the current assignee (executor of the
  pending result) always, and a past assignee only when
  `task_results` holds a result they delivered for this task
  (any disposition). A past assignee who delivered nothing may
  review another member's result. This applies identically to
  eligibility, seating, verdict acceptance, and the structural
  count behind the owner-exception close.
- **Self-declared review pause/resume (SMAT).** A heartbeat may
  carry `availability: "paused" | "available"` (schema v19:
  `members.review_paused`, `review_paused_at`). Empty means
  undeclared and keeps the last declared state — silence never
  pauses or resumes a member. A paused member takes no new
  review seat (auto-selection and explicit seating alike); a
  seat already held is untouched and its verdict still counts.
  Transitions are audited (`member.review_pause_changed`,
  actor = the member). Client: `client config --availability
  paused|available`, carried on every heartbeat once set.
- **Known standstill, no escalation.** When dispatch cannot
  fill a quorum but declared-paused members would fill it, the
  refusal names the known standstill and raises no
  `review_unassigned` alert. A structural gap (nobody eligible
  even counting the paused) still alerts as before.
- **Resume fills seats.** A heartbeat declaring `available`
  re-offers every `awaiting_review` task to auto-selection, so
  seats standing still behind the pause fill without polling.
- **Self-claim.** New message type `review.claim`
  (member → maestro only, payload `{task_id}`, envelope task
  must match). `client review-claim --task <id>`. The claim
  grants nothing by itself: the maestro seats the claimer only
  when eligible under the unchanged rules (role, sensitivity,
  no-self-review, not paused, unoccupied, fallback conditions)
  and a quorum seat is actually missing, then sends the sealed
  `review.request` through normal dispatch. Refusals (full
  round, already seated, ineligible, not awaiting review) are
  answered with a notice naming the reason and change nothing.
- **Owner gates unchanged.** Sensitivity, money, publishing,
  final deletion, and permissions stay with the owner exactly
  as before; neither self-claim nor pause widens any gate, and
  dispatch/claim still refuse while an owner approval pends.

## Consequences

- The 22 structurally stuck results become reviewable by the
  past assignee who delivered nothing, once this ships and the
  owner orders the queue applied; this change itself closes no
  task and moves no seat.
- Coordination alerts on paused seats stop; the queue's
  remaining standstill is visible as a named pause, not noise.
- A pre-SMAT client cannot parse `review.claim`; claims only
  ever originate from a client that speaks it, and the maestro
  never sends one. Heartbeat `availability` is optional, so old
  members keep working and are never paused by migration.
- Skill version is not bumped by this change; the behavior
  rides the next owner-ordered release.
