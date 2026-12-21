package maestro

import (
	"time"

	"wakilmesh/internal/store"
	"wakilmesh/internal/task"
)

// PresenceState is a member's freshness state for dispatch and
// reporting (owner addition 2026-12-13). Thresholds are documented
// here and printed by `maestro presence` so the state is never a
// guess:
//
//   - present: seen within Config.TaskAvailableSeenWithin
//     (default 15m) — exactly the available-queue dispatch window,
//     so "present" and "dispatch-eligible on freshness" agree.
//   - stale: seen within Config.PresenceStaleWithin (default 1h)
//     but past the present window. No available-queue dispatch;
//     named mail still queues durably.
//   - absent: unseen past the stale window, never seen, or
//     revoked. A running task held by an absent member is raised
//     through CheckStuck (reason member_absent) with an alert;
//     it is never silently reassigned.
//
// "Seen" is the newest of last announce, last heartbeat, and any
// other authenticated envelope from the member (last_seen_at).
type PresenceState string

const (
	PresencePresent PresenceState = "present"
	PresenceStale   PresenceState = "stale"
	PresenceAbsent  PresenceState = "absent"
)

// MemberPresence is one presence row: the roster member, its state,
// the age of each presence signal (nil = never recorded), and its
// in-flight tasks (assigned/running/repair/stuck/outcome_unknown).
type MemberPresence struct {
	Member       store.Member
	State        PresenceState
	AnnounceAge  *time.Duration
	HeartbeatAge *time.Duration
	SeenAge      *time.Duration
	RunningTasks []store.Task
	// Activity is the member's live state (idle/working) when it
	// is still fresh and, for working, the named task is still
	// in flight for this member. Empty means unknown: the member
	// never declared one, the heartbeat carrying it went stale,
	// or the task finished. ActivityTaskID is set only with
	// Activity == "working".
	Activity       string
	ActivityTaskID string
}

// liveActivity derives the displayable live state for one member
// at now. A declared state expires with the heartbeat that
// carried it (present window), and a working state whose task is
// no longer in flight for the member is finished work, not a
// live state — both read as unknown, never as a stale claim.
func liveActivity(member store.Member, inFlight []store.Task, now time.Time, presentWithin time.Duration) (string, string) {
	if member.ActivityState == "" || member.ActivityAt == nil {
		return "", ""
	}
	if now.Sub(*member.ActivityAt) > presentWithin {
		return "", ""
	}
	switch member.ActivityState {
	case "idle":
		return "idle", ""
	case "working":
		for _, t := range inFlight {
			if t.ID == member.ActivityTaskID {
				if t.Sensitivity == task.SensitivitySensitive {
					// Busy, yes; which task, no — the board's
					// sensitive rule covers the activity row too.
					return "working", ""
				}
				return "working", member.ActivityTaskID
			}
		}
	}
	return "", ""
}

// presenceStateAt computes the state for one member at now.
func presenceStateAt(member store.Member, now time.Time, presentWithin, staleWithin time.Duration) PresenceState {
	if member.Revoked || member.LastSeenAt == nil {
		return PresenceAbsent
	}
	age := now.Sub(*member.LastSeenAt)
	switch {
	case age <= presentWithin:
		return PresencePresent
	case age <= staleWithin:
		return PresenceStale
	default:
		return PresenceAbsent
	}
}

func ageOf(at *time.Time, now time.Time) *time.Duration {
	if at == nil {
		return nil
	}
	age := now.Sub(*at)
	if age < 0 {
		age = 0
	}
	return &age
}

// PresenceReport builds the presence rows for the whole roster at
// now under cfg's thresholds. It needs only the store, so the CLI
// can report presence without the maestro identity.
func PresenceReport(st *store.Store, cfg Config, now time.Time) ([]MemberPresence, error) {
	cfg.defaults()
	now = now.UTC()
	members, err := st.ListMembers()
	if err != nil {
		return nil, err
	}
	tasks, err := st.ListTasks("")
	if err != nil {
		return nil, err
	}
	// One predicate for "this task still occupies its member":
	// currentTaskState, shared with the team board. A narrower
	// presence set made a declared working state vanish the
	// moment its task moved to awaiting_review/paused_owner
	// while the board still showed the member busy with it
	// (PR #68 review, finding B).
	inFlight := make(map[string][]store.Task)
	for _, t := range tasks {
		if t.Assignee == "" || !currentTaskState(t.State) {
			continue
		}
		inFlight[t.Assignee] = append(inFlight[t.Assignee], t)
	}
	rows := make([]MemberPresence, 0, len(members))
	for _, member := range members {
		activity, activityTask := liveActivity(member, inFlight[member.Name], now, cfg.TaskAvailableSeenWithin)
		rows = append(rows, MemberPresence{
			Member:         member,
			State:          presenceStateAt(member, now, cfg.TaskAvailableSeenWithin, cfg.PresenceStaleWithin),
			AnnounceAge:    ageOf(member.LastAnnounceAt, now),
			HeartbeatAge:   ageOf(member.LastHeartbeatAt, now),
			SeenAge:        ageOf(member.LastSeenAt, now),
			RunningTasks:   inFlight[member.Name],
			Activity:       activity,
			ActivityTaskID: activityTask,
		})
	}
	return rows, nil
}

// Presence is PresenceReport at the service clock.
func (s *Service) Presence() ([]MemberPresence, error) {
	return PresenceReport(s.store, s.cfg, s.now())
}

// PresenceThresholds returns the effective present/stale windows so
// callers can print the documented thresholds next to the states.
func (s *Service) PresenceThresholds() (presentWithin, staleWithin time.Duration) {
	return s.cfg.TaskAvailableSeenWithin, s.cfg.PresenceStaleWithin
}

// DefaultPresenceThresholds returns the default windows for
// store-only callers (the presence CLI).
func DefaultPresenceThresholds() (presentWithin, staleWithin time.Duration) {
	var cfg Config
	cfg.defaults()
	return cfg.TaskAvailableSeenWithin, cfg.PresenceStaleWithin
}
