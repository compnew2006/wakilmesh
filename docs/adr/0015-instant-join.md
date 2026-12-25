# ADR-0015 — Instant join: one prompt, reply fingerprint, auto-confirm on match

Date: 2026-12-15. Owner order: a new member links immediately after
installing and replying — one install prompt under the owner's direct
order in the member's own chat, invite inside it, no evaluation phase
and no manual confirmation step in between.

## Decision

- An invite may be issued **instant** (`maestro invite --instant`,
  behind the same recorded owner approval as any invite). It stays
  one-time, short-lived (TTL at most 24h), hash-only at rest, and
  bound to one member name and one role. The role is worker or
  reviewer only: instant never grants maestro, a sensitive role, or
  any widened permission, and role changes remain sensitive actions.
- The member installs, initializes its identity, and **replies with
  its fingerprint in its own chat before joining**. The maestro
  records that reply value on the live instant invite
  (`maestro instant-expect --member <name> --fingerprint <fp>`)
  without asking the owner again — the owner's direct order in the
  member's chat (consent gate, PR #53) is the authorization, and the
  reply channel is the fingerprint security control, exactly as in
  ADR-0006.
- When the sealed join announcement's fingerprint matches the
  recorded expectation, the member is confirmed **in the join
  transaction itself** (`fingerprint.auto_confirmed`, audited), and
  the maestro assigns the first task. No intermediate manual step.
- A recorded expectation that does **not** match refuses the join
  visibly and audited (`fingerprint_mismatch`), without consuming
  the invite, so a corrected reply can still join.
- No recorded expectation means joined-pending: the announcement
  alone never auto-confirms. Expired, consumed, and revoked instant
  invites refuse exactly like ordinary invites.

## Limits, stated plainly

- The expectation is only as trustworthy as the reply channel: it is
  the fingerprint read from the member's own chat, never a value
  taken from the join announcement or any network content.
- Instant join removes the manual confirmation wait, not the consent
  gate: install text alone still authorizes nothing, a refusal is
  final, and sensitive work still waits for confirmation, a current
  skill version, and recorded owner approval per action.
- Schema v15 adds `invites.instant` and
  `invites.expected_fingerprint`; older invites default to
  non-instant with no expectation.

## Addendum 2026-12-25 — revoked member rejoin (skill 1.26.1)

Owner order after a live identity loss: a member whose identity was
revoked (state lost, new identity created) rejoined its mailbox and
announced a new fingerprint, but the maestro refused the join as
`revoked` before consuming the instant invite — there was no route
back under the same name.

Decision: the instant path is also the one route back. A revoked
member may rejoin under the same name **only** on a live instant
invite (owner-approved issuance, one-time, short-lived) whose
recorded expected fingerprint — from the member's own reply in the
owner's chat, recorded before joining — matches the announcement.
In the join transaction the keys and fingerprint are replaced,
roles come from the invite (unlike an ordinary rejoin, which keeps
the existing roles — a revoked identity's roles are not trusted to
carry over), revocation is lifted, and confirmation
is automatic; `member.revoked_rejoined` audits the old and new
fingerprints, the basis, and how many open tasks the name inherits
(tasks and review seats are keyed by name, so the new identity
receives the old one's open work — visible in the audit, never
silent). The old profile card and live activity
do not carry over.

Everything else stays refused for a revoked name and consumes
nothing: an ordinary invite, an instant invite with no recorded
expectation, or a mismatched fingerprint. Revocation is never
lifted on the announcement alone, and `RegisterMember` (no invite)
still refuses a revoked identity outright. Mail sealed to the old
keys is undecryptable to the new identity and is rejected visibly
with an ack; the maestro reissues still-valid work sealed to the
new keys instead of relying on the old envelopes.
