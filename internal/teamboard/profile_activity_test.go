package teamboard

import (
	"strings"
	"testing"

	"wakilmesh/internal/protocol"
)

// Profile card + live activity on the board (owner order
// 2026-12-21): round-trip, render, and closed-shape rejection.
// A working row may carry no task id (sensitive work).
func TestBoardProfileActivity(t *testing.T) {
	board := sampleBoard()
	board.Members[1].ProfileIntro = "ERP ومراجعة كود"
	board.Members[1].ProfilePlatform = "muse"
	board.Members[1].Activity = "working"
	board.Members[1].ActivityTaskID = "task-1"
	board.Members[2].Activity = "idle"

	payload, err := MarshalBoard(board)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseBoard(payload)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Members[1].ProfileIntro != "ERP ومراجعة كود" ||
		parsed.Members[1].Activity != "working" ||
		parsed.Members[1].ActivityTaskID != "task-1" ||
		parsed.Members[2].Activity != "idle" {
		t.Fatalf("board profile/activity lost: %+v", parsed.Members)
	}
	rendered := Render(parsed)
	for _, want := range []string{"profile: ERP ومراجعة كود [muse]", "activity: working on task-1", "activity: idle"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("render missing %q:\n%s", want, rendered)
		}
	}

	bad := []Member{
		{Name: "worker-a", Role: protocol.RoleWorker, Presence: PresencePresent,
			ProfileIntro: strings.Repeat("x", protocol.MaxProfileIntroRunes+1)},
		{Name: "worker-a", Role: protocol.RoleWorker, Presence: PresencePresent, Activity: "thinking"},
		{Name: "worker-a", Role: protocol.RoleWorker, Presence: PresencePresent,
			Activity: "idle", ActivityTaskID: "task-1"},
		{Name: "worker-a", Role: protocol.RoleWorker, Presence: PresencePresent,
			ActivityTaskID: "task-1"},
	}
	for i, member := range bad {
		b := sampleBoard()
		b.Members[1] = member
		if _, err := MarshalBoard(b); err == nil {
			t.Fatalf("bad member %d accepted: %+v", i, member)
		}
	}

	// Sensitive working: state without a task id is valid.
	b := sampleBoard()
	b.Members[1].Activity = "working"
	if _, err := MarshalBoard(b); err != nil {
		t.Fatalf("sensitive working row rejected: %v", err)
	}
}

// PR #68 review finding C: a long intro wraps instead of printing
// raw on one line, and the platform always shows.
func TestRenderWrapsLongProfileAndShowsPlatform(t *testing.T) {
	board := sampleBoard()
	board.Members[1].ProfileIntro = strings.TrimSpace(strings.Repeat("مراجعة كود وتوزيع مهام ", 12))
	board.Members[1].ProfilePlatform = "muse"
	rendered := Render(board)
	if !strings.Contains(rendered, "[muse]") {
		t.Fatalf("render missing platform:\n%s", rendered)
	}
	profileLines := 0
	for _, line := range strings.Split(rendered, "\n") {
		if strings.Contains(line, "profile:") || strings.HasPrefix(line, "           ") {
			profileLines++
			if len([]rune(line)) > profileRenderWidth+len("  profile: ") {
				t.Fatalf("profile line over width (%d runes): %q", len([]rune(line)), line)
			}
		}
	}
	if profileLines < 2 {
		t.Fatalf("long intro did not wrap (%d profile lines):\n%s", profileLines, rendered)
	}
	// Platform-only card still prints the platform.
	board.Members[1].ProfileIntro = ""
	if rendered := Render(board); !strings.Contains(rendered, "profile: [muse]") {
		t.Fatalf("platform-only render missing platform:\n%s", rendered)
	}
}
