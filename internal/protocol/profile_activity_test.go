package protocol

import (
	"strings"
	"testing"
	"time"
)

// Profile card + live activity ride the heartbeat as optional
// fields (owner order 2026-12-21): a pre-1.26 heartbeat without
// them still opens, and a declared card/state round-trips sealed.
func TestHeartbeatProfileActivityRoundTrip(t *testing.T) {
	maestro, _ := GenerateIdentity("maestro", RoleMaestro)
	worker, _ := GenerateIdentity("worker-a", RoleWorker)

	legacy, err := NewHeartbeatEnvelope(worker, maestro.Public(),
		HeartbeatPayload{SkillVersion: "wakilmesh/1.25.0"},
		"hb-legacy", "hb-legacy", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	payload, err := OpenHeartbeat(legacy, maestro)
	if err != nil {
		t.Fatal(err)
	}
	if payload.Profile != nil || payload.Activity != nil {
		t.Fatalf("legacy heartbeat invented profile/activity: %+v", payload)
	}

	env, err := NewHeartbeatEnvelope(worker, maestro.Public(),
		HeartbeatPayload{
			SkillVersion: CurrentSkillVersion,
			Profile:      &MemberProfile{Intro: "  ERP ومراجعة كود  ", Platform: "muse"},
			Activity:     &MemberActivity{State: ActivityWorking, TaskID: "task-1"},
		}, "hb-1", "hb-1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	payload, err = OpenHeartbeat(env, maestro)
	if err != nil {
		t.Fatal(err)
	}
	if payload.Profile == nil || payload.Profile.Intro != "ERP ومراجعة كود" ||
		payload.Profile.Platform != "muse" {
		t.Fatalf("profile mismatch: %+v", payload.Profile)
	}
	if payload.Activity == nil || payload.Activity.State != ActivityWorking ||
		payload.Activity.TaskID != "task-1" {
		t.Fatalf("activity mismatch: %+v", payload.Activity)
	}
}

func TestHeartbeatProfileActivityRejected(t *testing.T) {
	maestro, _ := GenerateIdentity("maestro", RoleMaestro)
	worker, _ := GenerateIdentity("worker-a", RoleWorker)
	cases := []HeartbeatPayload{
		// Intro over the 300-rune cap (Arabic runes count once).
		{Profile: &MemberProfile{Intro: strings.Repeat("ع", MaxProfileIntroRunes+1)}},
		{Profile: &MemberProfile{Intro: "line\nbreak"}},
		// Whitespace-only intro must not silently clear the card
		// (PR #68 review, finding D); empty is the intended clear.
		{Profile: &MemberProfile{Intro: "   "}},
		{Profile: &MemberProfile{Intro: " \t "}},
		{Profile: &MemberProfile{Platform: "has space"}},
		{Profile: &MemberProfile{Platform: strings.Repeat("x", 65)}},
		{Activity: &MemberActivity{State: "thinking"}},
		{Activity: &MemberActivity{State: ActivityWorking}},
		{Activity: &MemberActivity{State: ActivityWorking, TaskID: "has space"}},
		{Activity: &MemberActivity{State: ActivityIdle, TaskID: "task-1"}},
	}
	for i, payload := range cases {
		if _, err := NewHeartbeatEnvelope(worker, maestro.Public(), payload,
			"hb-bad", "hb-bad", time.Now()); err == nil {
			t.Fatalf("case %d accepted: %+v", i, payload)
		}
	}
	// Exactly at the cap is fine, and an empty profile (clear) is fine.
	if _, err := NewHeartbeatEnvelope(worker, maestro.Public(),
		HeartbeatPayload{Profile: &MemberProfile{Intro: strings.Repeat("ع", MaxProfileIntroRunes)}},
		"hb-cap", "hb-cap", time.Now()); err != nil {
		t.Fatalf("intro at cap rejected: %v", err)
	}
	if _, err := NewHeartbeatEnvelope(worker, maestro.Public(),
		HeartbeatPayload{Profile: &MemberProfile{}, Activity: &MemberActivity{State: ActivityIdle}},
		"hb-clear", "hb-clear", time.Now()); err != nil {
		t.Fatalf("empty profile / idle rejected: %v", err)
	}
}
