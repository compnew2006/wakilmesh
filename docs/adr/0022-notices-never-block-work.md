# ADR-0022 — Notices never block work; member-local queue

Owner order 2026-12-29: notices/approvals were sitting in front of
tasks (24 escalate notices cleared before three video tasks), and an
urgent change of mind could not jump the queue. Clarification: the
maestro sends every request at once; each agent manages its own
local queue.

Diagnosis: all maestro lifecycle notices are `escalate` envelopes,
and client claim priority was owner-override > notices/replies >
work, one claim per wake turn — so each notice cost a turn before
any task. Maestro-side offer-window parking also withheld bursts.

Decision: claim priority urgent owner override > work/unblocking
replies > notices; pending notices coalesce into one summary
attached to the next claim (marked done in the same transaction,
nothing lost or duplicated); the maestro no longer parks named
bursts (accept deadlines still stagger by queue position); the
client local pending cap default rises to 200 so bursts land in
the local queue. Urgent change-of-mind uses `owner.override`
(pause/narrow/escalate), outside load cap and quiet hours, claimed
before everything else.
