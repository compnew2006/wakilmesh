# ADR-0018: Heartbeat coalescing on mailbox drain

Date: 2026-12-20. Owner order 2026-12-20 05:42 Cairo.

## Context

On 2026-12-20 a new member's join envelope waited ~14 minutes
behind a backlog of ~1,926 unacked mailbox messages, almost all
heartbeats accumulated while `maestro serve` was down. The poll
processed pages oldest-first, one store write and one HTTP ack per
heartbeat (~180/minute, with repeated `database is locked`
warnings), so joins, tasks, and results queued behind presence
noise.

## Decision

- In each inbox page, only the newest heartbeat per sender is
  processed. Superseded heartbeats are acked without a store
  write, in chunked batches.
- A heartbeat carrying acked envelope IDs is **never** coalesced:
  ack IDs are sent exactly once (the client marks them sent when
  the relay accepts the heartbeat), so skipping one would strand
  redelivery. The maestro opens the sealed payload to check
  emptiness; a heartbeat that does not open goes through the
  normal rejection path.
- Non-heartbeat mail is never coalesced and keeps its order.
  Sender-mismatched heartbeats are not coalesced either; they
  keep the audited rejection.
- The relay gains batch ack (`POST /ack` with `ids`, capped at
  the 100-message page, recipient-scoped, idempotent). The
  single-id shape and its 404 contract are unchanged. The mailbox
  client falls back to individual acks against a relay that
  predates batch ack (400 for the ids shape), so a new maestro
  still drains against an old relay.
- `PollResult.Coalesced` counts superseded heartbeats per poll.

## Consequences

- Presence, skill version, and ack state are preserved: only a
  heartbeat that opens, is addressed to this maestro, and
  verifies against a non-revoked roster member counts as the
  newest, so a corrupt or forged newest heartbeat cannot
  supersede valid ones queued before it. Every ack-carrying
  heartbeat is processed, and a duplicate heartbeat still
  applies its acked IDs.
- A forged empty heartbeat superseded by a newer valid one is
  acked without an audited rejection; it touches no presence
  state.
- Batch ack is chunked at 50 IDs in the client and the Worker:
  D1 caps bound parameters at 100, which a full-page batch
  would exceed. The client verifies the relay's acked count.
- Skill version wakilmesh/1.25.0. Rollout: relay and maestro
  first (batch ack + coalescing), then the signed-manifest
  update broadcast per ADR-0017.
