# ADR-0019: Member profile card and live activity

Date: 2026-12-21. Owner order 2026-12-21 01:46 Cairo
(proposals 1 and 4 borrowed from Pachat's surface, plus the
connected training-data layers).

## Context

The team board (ADR-0016) shows who is present and what task
occupies them, but not what each member is good at, and not
whether a present member with no in-flight task is actually
free or quietly busy. Both answers used to require asking
around — the owner as relay again.

## Decision

- **No new message type.** The profile card (`intro` ≤ 300
  runes, `platform` ≤ 64 bytes, no spaces/control characters)
  and the live activity (`idle`, or `working` on one named
  task) are optional fields inside the existing signed, sealed
  `heartbeat` payload. A member below 1.26.0 omits both and
  stays fully compatible with a new maestro; a new member's
  fields require the maestro to be upgraded first (the usual
  maestro-first rollout).
- The member sets its own card/state locally (`client config
  --profile-intro/--profile-platform/--activity/
  --activity-task`); the client validates with the same
  protocol rules and refuses an oversize intro with a clear
  error, never a truncation. An empty intro clears the card;
  never declaring one leaves the maestro's copy untouched.
- The maestro stores the card on the roster (schema v16) and
  shows it on the team board, in `maestro presence`, and in
  `maestro members`. The intro is teammate-readable by design:
  no secrets in it (SKILL.md section 19).
- **Activity expires by itself.** It displays only while the
  heartbeat carrying it is inside the present window, and
  `working` only while the named task is still in flight for
  that member. A sensitive task displays as plain `working`
  with no task id, matching the board's sensitive rule.
  Activity is self-declared state only — not content
  monitoring; an undeclared state reads as unknown, not idle.

## Training-data layers (same order)

- **Raw:** profile changes (`member.profile_changed`) and
  activity transitions (`member.activity_changed`) are
  append-only audit events with time, member, and task. A
  heartbeat restating the same state writes nothing. The
  profile audit detail carries platform and intro rune count
  only — never the intro text, so the audit log does not
  become a second copy of member free text.
- **Cleaned:** the DSPy sidecar export derives numbers and
  booleans only, joined to the task by task id:
  `activity_transitions`, `working_seconds`,
  `idle_before_accept_seconds`,
  `profile_present_at_assignment`. The assignee name is read
  only to join audit events and never exports; intro text and
  platform never export (forbidden-field list enforced).
- **Golden:** no new golden examples are created here. Because
  the cleaned features sit on the same export row as the
  existing review/owner outcome labels, labelled examples can
  pick them up later without a schema change.
- Out of this change, by the owner's scope: encrypted backups
  of the training store and the sample-size gate remain as
  they are (sidecar README), not rebuilt here.

## Consequences

- Schema v15 → v16 adds five roster columns with defaults;
  existing databases migrate in place.
- Skill 1.26.0. Sensitive floor unchanged.
- A member that never updates keeps working; it just has no
  card and unknown activity.
