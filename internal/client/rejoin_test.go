package client_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wakilmesh/internal/client"
	"wakilmesh/internal/maestro"
	"wakilmesh/internal/protocol"
	"wakilmesh/internal/store"
)

// Rejoin is the recovery for the stranded state a refused join
// leaves behind: joined_at is set when the relay accepts the join
// envelope, so a maestro refusal (acked away at the relay, never
// seen by the client) leaves Join refusing as already joined with
// no way to present a live invite again. Rejoin presents a fresh
// sealed envelope under the same identity; the maestro-side invite
// and recorded-fingerprint checks stay the guard.
func TestRejoinAfterStrandedJoin(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()

	// Before any join, rejoin is not a shortcut around join.
	if err := f.client.Rejoin(ctx, "some-secret"); !errors.Is(err, client.ErrNotJoined) {
		t.Fatalf("rejoin before join: %v, want ErrNotJoined", err)
	}
	f.join()
	status, err := f.client.Status()
	if err != nil || !status.Joined || status.JoinedAt == nil {
		t.Fatalf("status after join: %+v err=%v", status, err)
	}
	joinedAt := *status.JoinedAt

	// Join still refuses, and now points at the recovery.
	if err := f.client.Join(ctx, "another-secret"); !errors.Is(err, client.ErrAlreadyJoined) {
		t.Fatalf("second join: %v, want ErrAlreadyJoined", err)
	} else if !strings.Contains(err.Error(), "rejoin") {
		t.Fatalf("already-joined error does not name the recovery: %v", err)
	}
	// A live invite must be presented; rejoin never fires bare.
	if err := f.client.Rejoin(ctx, ""); err == nil {
		t.Fatal("rejoin without invite succeeded")
	}
	if msgs := f.mailbox.allFor("maestro"); len(msgs) != 1 {
		t.Fatalf("relay messages before rejoin: %d, want 1", len(msgs))
	}

	f.now = t0.Add(time.Hour)
	if err := f.client.Rejoin(ctx, "fresh-invite-secret"); err != nil {
		t.Fatal(err)
	}
	msgs := f.mailbox.allFor("maestro")
	if len(msgs) != 2 {
		t.Fatalf("relay messages after rejoin: %d, want 2", len(msgs))
	}
	if strings.Contains(msgs[1].Body, "fresh-invite-secret") {
		t.Fatal("rejoin invite secret travelled in plaintext")
	}
	first, err := protocol.Decode([]byte(msgs[0].Body))
	if err != nil {
		t.Fatal(err)
	}
	second, err := protocol.Decode([]byte(msgs[1].Body))
	if err != nil {
		t.Fatal(err)
	}
	if second.ID == first.ID || !strings.HasPrefix(second.ID, "c-rejoin-") {
		t.Fatalf("rejoin envelope id %q, want a fresh c-rejoin- id (first %q)", second.ID, first.ID)
	}
	if !second.Encrypted || second.Type != protocol.MessageMemberAnnounce || second.From != "worker-a" {
		t.Fatalf("rejoin envelope: %+v", second)
	}
	payload, err := protocol.OpenJoin(second, f.maestro)
	if err != nil {
		t.Fatal(err)
	}
	if payload.InviteSecret != "fresh-invite-secret" ||
		payload.Fingerprint != f.client.Fingerprint() ||
		payload.Identity.Member != "worker-a" || payload.Identity.Role != protocol.RoleWorker {
		t.Fatalf("rejoin payload: %+v", payload)
	}
	// Local joined state is untouched: joined_at keeps the
	// original join time, identity and token unchanged.
	status, err = f.client.Status()
	if err != nil || !status.Joined || status.JoinedAt == nil || !status.JoinedAt.Equal(joinedAt) {
		t.Fatalf("status after rejoin: %+v err=%v, want joined_at %v", status, err, joinedAt)
	}
	outbound, err := f.client.Outbound(10)
	if err != nil || len(outbound) != 2 {
		t.Fatalf("outbound after rejoin: %+v err=%v", outbound, err)
	}
	for _, item := range outbound {
		if item.State != client.StateSent {
			t.Fatalf("outbound item not sent: %+v", item)
		}
	}
}

// A rejoin envelope still pending outbound (relay down) is
// delivered by the next rejoin instead of queueing a second
// envelope behind it; the invite presented on the retry is not
// consumed locally.
func TestRejoinDeliversPendingEnvelopeFirst(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()
	f.join()

	f.mailbox.setFail(false, true, false)
	if err := f.client.Rejoin(ctx, "pending-invite-secret"); err == nil {
		t.Fatal("rejoin with relay send down succeeded")
	}
	if msgs := f.mailbox.allFor("maestro"); len(msgs) != 1 {
		t.Fatalf("relay messages while down: %d, want 1", len(msgs))
	}
	f.mailbox.setFail(false, false, false)
	if err := f.client.Rejoin(ctx, "retry-invite-secret"); err != nil {
		t.Fatal(err)
	}
	msgs := f.mailbox.allFor("maestro")
	if len(msgs) != 2 {
		t.Fatalf("relay messages after retry: %d, want 2 (pending delivered, none queued behind it)", len(msgs))
	}
	env, err := protocol.Decode([]byte(msgs[1].Body))
	if err != nil {
		t.Fatal(err)
	}
	payload, err := protocol.OpenJoin(env, f.maestro)
	if err != nil {
		t.Fatal(err)
	}
	if payload.InviteSecret != "pending-invite-secret" {
		t.Fatalf("delivered envelope carries %q, want the pending presentation", payload.InviteSecret)
	}
}

// A pending envelope that fails permanently during the rejoin
// flush delivered nothing, so rejoin must not report success: it
// presents a fresh envelope with the invite given in the same
// call. (Independent review finding on PR #76.)
func TestRejoinPendingPermanentFailurePresentsFreshEnvelope(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()
	f.join()

	// Queue a pending rejoin envelope while the relay send is down.
	f.mailbox.setFail(false, true, false)
	if err := f.client.Rejoin(ctx, "doomed-invite-secret"); err == nil {
		t.Fatal("rejoin with relay send down succeeded")
	}
	f.mailbox.setFail(false, false, false)
	// The pending envelope's delivery now fails permanently (409);
	// the fresh presentation in the same call must still land.
	f.mailbox.setConflictNextSend()
	if err := f.client.Rejoin(ctx, "fresh-invite-secret"); err != nil {
		t.Fatal(err)
	}
	msgs := f.mailbox.allFor("maestro")
	if len(msgs) != 2 {
		t.Fatalf("relay messages: %d, want 2 (original join + fresh rejoin)", len(msgs))
	}
	env, err := protocol.Decode([]byte(msgs[1].Body))
	if err != nil {
		t.Fatal(err)
	}
	payload, err := protocol.OpenJoin(env, f.maestro)
	if err != nil {
		t.Fatal(err)
	}
	if payload.InviteSecret != "fresh-invite-secret" {
		t.Fatalf("delivered envelope carries %q, want the fresh presentation", payload.InviteSecret)
	}
	outbound, err := f.client.Outbound(10)
	if err != nil || len(outbound) != 3 {
		t.Fatalf("outbound: %+v err=%v, want join + failed + fresh", outbound, err)
	}
	wantStates := []string{client.StateSent, client.StateFailed, client.StateSent}
	for i, want := range wantStates {
		if outbound[i].State != want {
			t.Fatalf("outbound[%d] state=%s, want %s (%+v)", i, outbound[i].State, want, outbound[i])
		}
	}
}

// End to end, the live incident shape: a revoked name's new
// identity joins locally (relay accepts, joined=true) but the
// maestro refuses the join as revoked before consuming the instant
// invite. The client is stranded until rejoin presents the same
// still-live instant invite in a fresh envelope; with the recorded
// expected fingerprint matching, the maestro lifts the revocation
// and auto-confirms (ADR-0015).
func TestRejoinRecoversRefusedRevokedJoinEndToEnd(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, nil)

	st, err := store.Open(filepath.Join(t.TempDir(), "maestro.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.RegisterMember(f.maestro.Public(), "skill-1", nil, "owner", t0); err != nil {
		t.Fatal(err)
	}
	if err := st.ConfirmFingerprint("maestro", f.maestro.Fingerprint(), "owner", t0); err != nil {
		t.Fatal(err)
	}
	// The old identity of worker-a, revoked after identity loss.
	old := mustIdentity(t, "worker-a", protocol.RoleWorker)
	if _, err := st.RegisterMember(old.Public(), "skill-1", nil, "owner", t0); err != nil {
		t.Fatal(err)
	}
	if err := st.ConfirmFingerprint("worker-a", old.Fingerprint(), "owner", t0); err != nil {
		t.Fatal(err)
	}
	if err := st.RevokeMember("worker-a", "owner", "identity lost", t0); err != nil {
		t.Fatal(err)
	}
	f.mailbox.seedInvite("maestro", "mailbox-invite-maestro")
	maestroToken, err := maestro.JoinMailbox(ctx, f.server.URL, "maestro", "mailbox-invite-maestro", nil)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := maestro.NewService(st, f.maestro,
		&maestro.MailboxClient{BaseURL: f.server.URL, Member: "maestro", Token: maestroToken},
		maestro.Config{Now: func() time.Time { return f.now }}, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Instant invite for the new identity, expectation recorded
	// from the member's reply — but the first join is refused
	// before the revoked-rejoin route is live on the maestro
	// (simulated here by joining with an ordinary invite, which
	// the maestro refuses for a revoked name without consuming).
	ordinary, err := issueInviteApproved(t, st, "worker-a", protocol.RoleWorker, time.Hour, t0)
	if err != nil {
		t.Fatal(err)
	}
	f.mailbox.seedInvite("worker-a", "mailbox-invite-worker")
	if err := f.client.JoinMailbox(ctx, "mailbox-invite-worker"); err != nil {
		t.Fatal(err)
	}
	if err := f.client.Join(ctx, ordinary.Secret); err != nil {
		t.Fatal(err)
	}
	res, err := svc.PollMailbox(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Joined != 0 || res.Rejected != 1 {
		t.Fatalf("maestro poll refused join: %+v, want one rejection", res)
	}
	member, ok, err := st.GetMember("worker-a")
	if err != nil || !ok || !member.Revoked || member.Confirmed {
		t.Fatalf("member after refusal: %+v ok=%v err=%v, want revoked unconfirmed", member, ok, err)
	}
	// Stranded: locally joined, join refuses again.
	if status, err := f.client.Status(); err != nil || !status.Joined {
		t.Fatalf("client status after refusal: %+v err=%v, want joined=true", status, err)
	}
	if err := f.client.Join(ctx, ordinary.Secret); !errors.Is(err, client.ErrAlreadyJoined) {
		t.Fatalf("join after refusal: %v, want ErrAlreadyJoined", err)
	}

	// The owner-approved instant invite with the recorded
	// expectation is the guard; rejoin presents it in a fresh
	// envelope under the same identity.
	req, err := st.RequestInviteWithOptions("worker-a", protocol.RoleWorker, time.Hour,
		store.InviteOptions{Instant: true}, "maestro", "revoked rejoin", t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.DecideOwnerApproval(req.ID, true, "owner", "approved", t0); err != nil {
		t.Fatal(err)
	}
	instant, err := st.IssueApprovedInvite(req.ID, "maestro", t0)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ExpectInstantFingerprint("worker-a", f.client.Fingerprint(), "maestro", t0); err != nil {
		t.Fatal(err)
	}
	if err := f.client.Rejoin(ctx, instant.Secret); err != nil {
		t.Fatal(err)
	}
	res, err = svc.PollMailbox(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Joined != 1 || res.Rejected != 0 {
		t.Fatalf("maestro poll rejoin: %+v, want one joined", res)
	}
	member, ok, err = st.GetMember("worker-a")
	if err != nil || !ok || member.Revoked || !member.Confirmed {
		t.Fatalf("member after rejoin: %+v ok=%v err=%v, want active confirmed", member, ok, err)
	}
	if member.Fingerprint != f.client.Fingerprint() {
		t.Fatalf("member fingerprint %s, want client %s", member.Fingerprint, f.client.Fingerprint())
	}
	// The instant invite was consumed exactly once: replaying it
	// through another rejoin is refused at the maestro and the
	// confirmed membership is untouched.
	if err := f.client.Rejoin(ctx, instant.Secret); err != nil {
		t.Fatal(err)
	}
	res, err = svc.PollMailbox(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Joined != 0 || res.Rejected != 1 {
		t.Fatalf("maestro poll replayed invite: %+v, want one rejection", res)
	}
	member, _, _ = st.GetMember("worker-a")
	if member.Revoked || !member.Confirmed || member.Fingerprint != f.client.Fingerprint() {
		t.Fatalf("member after replay refusal: %+v", member)
	}
}
