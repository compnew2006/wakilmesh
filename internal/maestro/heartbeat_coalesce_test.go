package maestro

import (
	"context"
	"fmt"
	"testing"
	"time"

	"wakilmesh/internal/protocol"
)

// ADR-0018: a heartbeat backlog must not delay a join envelope
// queued behind it. Only the newest heartbeat per member is
// processed; superseded empty heartbeats are batch-acked.
func TestPollCoalescesHeartbeatBacklogBeforeJoin(t *testing.T) {
	f := newFixture(t, Config{})
	f.registerDirect(t)
	ctx := context.Background()

	for i := 0; i < 50; i++ {
		hb, err := protocol.NewHeartbeatEnvelope(f.worker, f.maestro.Public(),
			protocol.HeartbeatPayload{SkillVersion: protocol.CurrentSkillVersion},
			fmt.Sprintf("hb-old-%d", i), fmt.Sprintf("hb-old-%d", i), t0)
		if err != nil {
			t.Fatal(err)
		}
		f.sendViaMailbox(t, hb)
	}
	// Join envelope behind the backlog.
	issued, err := issueInviteApproved(t, f.st, "worker-b", protocol.RoleWorker, time.Hour, t0)
	if err != nil {
		t.Fatal(err)
	}
	workerB := mustIdentity(t, "worker-b", protocol.RoleWorker)
	f.joinMailbox(t, "worker-b")
	joinEnv, err := protocol.NewJoinEnvelope(workerB, f.maestro.Public(),
		issued.Secret, protocol.CurrentSkillVersion, nil, "join-b", "join-b", t0)
	if err != nil {
		t.Fatal(err)
	}
	f.sendViaMailbox(t, joinEnv)
	for i := 0; i < 10; i++ {
		hb, err := protocol.NewHeartbeatEnvelope(f.worker, f.maestro.Public(),
			protocol.HeartbeatPayload{SkillVersion: protocol.CurrentSkillVersion},
			fmt.Sprintf("hb-new-%d", i), fmt.Sprintf("hb-new-%d", i), t0)
		if err != nil {
			t.Fatal(err)
		}
		f.sendViaMailbox(t, hb)
	}

	res, err := f.svc.PollMailbox(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Joined != 1 {
		t.Fatalf("join behind backlog not processed: %+v", res)
	}
	if res.Coalesced != 59 {
		t.Fatalf("coalesced=%d want 59 (%+v)", res.Coalesced, res)
	}
	if got := f.mailbox.inboxCount("maestro"); got != 0 {
		t.Fatalf("maestro inbox=%d want 0", got)
	}
	// 61 messages, but only a handful of ack calls: two batch
	// flushes plus join and newest heartbeat.
	if f.mailbox.ackCalls > 6 {
		t.Fatalf("ack calls=%d, batching not effective", f.mailbox.ackCalls)
	}
	member, ok, err := f.st.GetMember("worker-a")
	if err != nil || !ok || member.LastHeartbeatAt == nil {
		t.Fatalf("newest heartbeat not recorded: %+v ok=%v err=%v", member, ok, err)
	}
	joined, ok, err := f.st.GetMember("worker-b")
	if err != nil || !ok {
		t.Fatalf("worker-b not on roster: ok=%v err=%v", ok, err)
	}
	_ = joined
}

// A heartbeat carrying acked IDs is never coalesced: ack IDs are
// sent exactly once, so skipping it would strand redelivery.
func TestPollNeverCoalescesAckCarryingHeartbeat(t *testing.T) {
	f := newFixture(t, Config{})
	f.registerDirect(t)
	ctx := context.Background()

	// Route one envelope to the reviewer so it sits pending.
	env := sealedEnv(t, f.worker, f.reviewer.Public(), "r-ack",
		protocol.MessageEscalate, "task-1", []byte(`{"result":"done"}`), t0)
	f.sendViaMailbox(t, env)
	if _, err := f.svc.PollMailbox(ctx); err != nil {
		t.Fatal(err)
	}
	if pending, _ := f.st.PendingFor("reviewer-a", 10); len(pending) != 1 {
		t.Fatalf("pending=%+v want 1", pending)
	}
	// Older ack-carrying heartbeat, then a newer empty one.
	hbAck, err := protocol.NewHeartbeatEnvelope(f.reviewer, f.maestro.Public(),
		protocol.HeartbeatPayload{SkillVersion: "skill-1", AckedIDs: []string{"r-ack"}},
		"hb-ack", "hb-ack", t0)
	if err != nil {
		t.Fatal(err)
	}
	f.sendViaMailbox(t, hbAck)
	hbNew, err := protocol.NewHeartbeatEnvelope(f.reviewer, f.maestro.Public(),
		protocol.HeartbeatPayload{SkillVersion: "skill-1"},
		"hb-new", "hb-new", t0)
	if err != nil {
		t.Fatal(err)
	}
	f.sendViaMailbox(t, hbNew)

	res, err := f.svc.PollMailbox(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Coalesced != 0 {
		t.Fatalf("ack-carrying heartbeat coalesced: %+v", res)
	}
	if pending, _ := f.st.PendingFor("reviewer-a", 10); len(pending) != 0 {
		t.Fatalf("ack lost, mail still pending: %+v", pending)
	}
}

// A forged/corrupt newest heartbeat must not supersede a valid
// one queued before it.
func TestPollForgedNewestHeartbeatDoesNotSupersedeValid(t *testing.T) {
	f := newFixture(t, Config{})
	f.registerDirect(t)
	ctx := context.Background()

	hb, err := protocol.NewHeartbeatEnvelope(f.worker, f.maestro.Public(),
		protocol.HeartbeatPayload{SkillVersion: "skill-valid"}, "hb-valid", "hb-valid", t0)
	if err != nil {
		t.Fatal(err)
	}
	f.sendViaMailbox(t, hb)
	// Same claimed name, different keys: signature will not verify
	// against the roster.
	impostor := mustIdentity(t, "worker-a", protocol.RoleWorker)
	forged, err := protocol.NewHeartbeatEnvelope(impostor, f.maestro.Public(),
		protocol.HeartbeatPayload{SkillVersion: "skill-forged"}, "hb-forged", "hb-forged", t0)
	if err != nil {
		t.Fatal(err)
	}
	f.sendViaMailbox(t, forged)

	res, err := f.svc.PollMailbox(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Coalesced != 0 {
		t.Fatalf("valid heartbeat coalesced behind forged newest: %+v", res)
	}
	member, ok, err := f.st.GetMember("worker-a")
	if err != nil || !ok || member.LastHeartbeatAt == nil || member.SkillVersion != "skill-valid" {
		t.Fatalf("presence/skill not from valid heartbeat: %+v ok=%v err=%v", member, ok, err)
	}
}
