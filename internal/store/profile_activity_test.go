package store

import (
	"strings"
	"testing"
	"time"

	"wakilmesh/internal/protocol"
)

// Profile card + live activity storage (owner order 2026-12-21):
// a heartbeat profile replaces the card (empty clears, nil
// keeps), activity transitions land in the append-only audit log
// exactly once per change, and the audit detail never carries
// the intro text.
func TestTouchHeartbeatStateProfileAndActivity(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	worker, err := protocol.GenerateIdentity("worker-a", protocol.RoleWorker)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)
	if _, err := st.RegisterMember(worker.Public(), protocol.CurrentSkillVersion, nil, "owner", t0); err != nil {
		t.Fatal(err)
	}

	profile := &protocol.MemberProfile{Intro: "ERP ومراجعة", Platform: "muse"}
	working := &protocol.MemberActivity{State: protocol.ActivityWorking, TaskID: "task-1"}
	if err := st.TouchHeartbeatState("worker-a", protocol.CurrentSkillVersion, profile, working, "", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	member, _, err := st.GetMember("worker-a")
	if err != nil {
		t.Fatal(err)
	}
	if member.ProfileIntro != "ERP ومراجعة" || member.ProfilePlatform != "muse" {
		t.Fatalf("profile not stored: %+v", member)
	}
	if member.ActivityState != "working" || member.ActivityTaskID != "task-1" ||
		member.ActivityAt == nil || !member.ActivityAt.Equal(t0.Add(time.Minute)) {
		t.Fatalf("activity not stored: %+v", member)
	}

	// Same state restated: no second transition event. Nil
	// profile/activity: card and state kept.
	if err := st.TouchHeartbeatState("worker-a", protocol.CurrentSkillVersion, nil, working, "", t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := st.TouchHeartbeatState("worker-a", protocol.CurrentSkillVersion, nil, nil, "", t0.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	member, _, _ = st.GetMember("worker-a")
	if member.ProfileIntro != "ERP ومراجعة" || member.ActivityState != "working" {
		t.Fatalf("nil profile/activity rewrote state: %+v", member)
	}

	// Transition to idle, then clear the card.
	idle := &protocol.MemberActivity{State: protocol.ActivityIdle}
	if err := st.TouchHeartbeatState("worker-a", protocol.CurrentSkillVersion,
		&protocol.MemberProfile{}, idle, "", t0.Add(4*time.Minute)); err != nil {
		t.Fatal(err)
	}
	member, _, _ = st.GetMember("worker-a")
	if member.ProfileIntro != "" || member.ProfilePlatform != "" ||
		member.ActivityState != "idle" || member.ActivityTaskID != "" {
		t.Fatalf("clear/idle not stored: %+v", member)
	}

	entries, err := st.AuditForSubject("worker-a")
	if err != nil {
		t.Fatal(err)
	}
	var profileEvents, activityEvents int
	for _, e := range entries {
		switch e.Kind {
		case "member.profile_changed":
			profileEvents++
			if strings.Contains(e.Detail, "ERP") {
				t.Fatalf("audit detail carries intro text: %s", e.Detail)
			}
		case "member.activity_changed":
			activityEvents++
			if !strings.Contains(e.Detail, "task-1") && activityEvents == 1 {
				t.Fatalf("first activity event lost its task: %s", e.Detail)
			}
		}
	}
	if profileEvents != 2 {
		t.Fatalf("profile events = %d, want 2 (set + clear)", profileEvents)
	}
	if activityEvents != 2 {
		t.Fatalf("activity events = %d, want 2 (working + idle, restate deduped)", activityEvents)
	}

	// Oversize intro is refused at the store gate too.
	bad := &protocol.MemberProfile{Intro: strings.Repeat("x", protocol.MaxProfileIntroRunes+1)}
	if err := st.TouchHeartbeatState("worker-a", protocol.CurrentSkillVersion, bad, nil, "", t0.Add(5*time.Minute)); err == nil {
		t.Fatal("oversize intro accepted by store")
	}
}

// PR #68 review finding A: a real v15-shaped members table (the
// five v16 columns physically absent, not just version-stamped
// back) migrates through the ALTER path: members survive, the
// new columns take their defaults, and a profile write after
// migration reads back.
func TestSchemaV15MigratesToCurrentProfileColumns(t *testing.T) {
	st, path := openTemp(t)
	seedTeam(t, st)
	for _, col := range []string{
		"profile_intro", "profile_platform",
		"activity_state", "activity_task_id", "activity_at",
	} {
		if _, err := st.db.Exec(`ALTER TABLE members DROP COLUMN ` + col); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.db.Exec(
		`UPDATE meta SET value = '15' WHERE key = 'schema_version'`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var version string
	if err := reopened.db.QueryRow(
		`SELECT value FROM meta WHERE key = 'schema_version'`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != "19" {
		t.Fatalf("schema_version=%q, want 19", version)
	}
	members, err := reopened.ListMembers()
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 3 {
		t.Fatalf("members after migration = %d, want 3 (seed team)", len(members))
	}
	for _, m := range members {
		if m.ProfileIntro != "" || m.ProfilePlatform != "" ||
			m.ActivityState != "" || m.ActivityTaskID != "" || m.ActivityAt != nil {
			t.Fatalf("migrated member %s has non-default profile/activity: %+v", m.Name, m)
		}
	}
	// A profile/activity write on the migrated columns reads back.
	t0 := time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)
	profile := &protocol.MemberProfile{Intro: "بعد الترحيل", Platform: "muse"}
	working := &protocol.MemberActivity{State: protocol.ActivityWorking, TaskID: "task-1"}
	if err := reopened.TouchHeartbeatState("worker-a", protocol.CurrentSkillVersion, profile, working, "", t0); err != nil {
		t.Fatal(err)
	}
	member, _, err := reopened.GetMember("worker-a")
	if err != nil {
		t.Fatal(err)
	}
	if member.ProfileIntro != "بعد الترحيل" || member.ProfilePlatform != "muse" ||
		member.ActivityState != "working" || member.ActivityTaskID != "task-1" {
		t.Fatalf("post-migration profile write not readable: %+v", member)
	}
}
