package maestro

import (
	"testing"
	"time"

	"wakilmesh/internal/store"
)

// FuzzPresenceStateAt: heartbeat/presence classification must be
// total and monotone — a revoked or never-seen member is always
// absent (never dispatch-eligible), and as the last-seen age grows
// the state can only move present → stale → absent, never back.
func FuzzPresenceStateAt(f *testing.F) {
	f.Add(int64(0), int64(15), int64(60), false, true)
	f.Add(int64(3600), int64(15), int64(60), false, true)
	f.Add(int64(-100), int64(15), int64(60), true, true)
	f.Add(int64(100), int64(15), int64(60), false, false)
	f.Fuzz(func(t *testing.T, ageSec, presentMin, staleMin int64, revoked, seen bool) {
		// Keep thresholds in a sane, ordered range like Config
		// defaults enforce; the property is about classification.
		if presentMin < 0 {
			presentMin = -presentMin
		}
		if staleMin < presentMin {
			staleMin = presentMin
		}
		presentWithin := time.Duration(presentMin%100000) * time.Minute
		staleWithin := presentWithin + time.Duration(staleMin%100000)*time.Minute
		now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
		member := store.Member{Revoked: revoked}
		if seen {
			at := now.Add(-time.Duration(ageSec) * time.Second)
			member.LastSeenAt = &at
		}
		state := presenceStateAt(member, now, presentWithin, staleWithin)
		switch state {
		case PresencePresent, PresenceStale, PresenceAbsent:
		default:
			t.Fatalf("unknown presence state %q", state)
		}
		if revoked || !seen {
			if state != PresenceAbsent {
				t.Fatalf("revoked=%v seen=%v classified %q, want absent", revoked, seen, state)
			}
			return
		}
		// Monotonicity: an older last-seen must not classify fresher.
		rank := map[PresenceState]int{PresencePresent: 0, PresenceStale: 1, PresenceAbsent: 2}
		older := member
		at := member.LastSeenAt.Add(-time.Hour)
		older.LastSeenAt = &at
		if rank[presenceStateAt(older, now, presentWithin, staleWithin)] < rank[state] {
			t.Fatalf("older heartbeat classified fresher than %q", state)
		}
	})
}
