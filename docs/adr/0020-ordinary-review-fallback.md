# ADR-0020: Ordinary review fallback

Date: 2026-12-25. Owner decision 2026-12-25.

## Context

Ordinary work — customer voice transcription and analysis —
waited in `awaiting_review` behind code-review work because
review seats required the `reviewer` role and the qualified
reviewer was absent, while a present worker (member-b) was
ineligible. There was no classification distinguishing ordinary
work from code review: every task was `sensitivity=normal`,
`mode=named`, so the distinction has to be explicit per task,
never guessed from a title.

## Decision

- **Explicit per-task mark.** `tasks.ordinary_fallback`
  (default off), set at creation (`task-assign
  --ordinary-fallback`) or later (`maestro
  task-ordinary-fallback --task <id> --enable|--disable
  --reason <recorded reason>`, actor + reason audited).
  Marking non-normal (`large`/`sensitive`) or closed work is
  refused.
- **Narrow eligibility.** A worker (never the maestro) may take
  the seat only when every condition holds: the task is
  marked, sensitivity is `normal`, the result has waited
  **2 hours** in `awaiting_review` (from
  `tasks.awaiting_review_since`, stamped on the transition;
  pre-v18 rows backfill from `updated_at`, the documented
  stand-in), the member was seen within the presence present
  window (15 minutes), and the member carries no load — no
  occupying task (`occupyingTaskForTx`, the load condition)
  and no other unrecorded review seat. No self-review:
  executor and past assignees stay ineligible. Qualified
  reviewers remain eligible immediately and are always
  auto-selected before a fallback worker.
- **Code review unchanged.** Unmarked, `large`, and
  `sensitive` tasks keep the reviewer-only rule however long
  they wait. Raising a marked task to sensitive ends fallback
  eligibility at once: a fallback seat is ineligible under
  sensitive exactly like an unconfirmed seat (verdict
  invalidated on raise, seat replaced before dispatch), and a
  fallback verdict is refused if the mark was withdrawn or the
  sensitivity is no longer normal.
- **Closure says so.** The seat records
  `review_assignments.ordinary_fallback`; review detail
  (`task-show`, evidence export), the closure audit entries,
  the accepted summary, and the closure alert/notice all carry
  the exact wording **"closed without a qualified reviewer
  (ordinary fallback)"**, so a fallback closure never reads as
  a qualified review.

## Consequences

- Schema v17 → v18 adds `tasks.ordinary_fallback`,
  `tasks.awaiting_review_since`, and
  `review_assignments.ordinary_fallback`, all with defaults;
  existing databases migrate in place, awaiting rows backfill
  the wait start from `updated_at`.
- Maestro-side only: no wire, message, or member change; a
  worker receives the same sealed `review.request` shape.
  Skill version unchanged.
- The owner exception close is unchanged: it still counts
  structurally eligible qualified reviewers only, so it remains
  the owner's recorded exception for a missing qualified
  quorum, never a shortcut around one.
