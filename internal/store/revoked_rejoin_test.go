package store

import (
	"errors"
	"strings"
	"testing"
	"time"

	"wakilmesh/internal/protocol"
)

// revokedMember registers an identity, confirms it, then revokes
// it: the identity-loss state a rejoin has to recover from.
func revokedMember(t *testing.T, st *Store, name string, role protocol.Role) *protocol.Identity {
	t.Helper()
	old := mustIdentity(t, name, role)
	if _, err := st.RegisterMember(old.Public(), protocol.CurrentSkillVersion, nil, "maestro", t0); err != nil {
		t.Fatal(err)
	}
	if err := st.ConfirmFingerprint(name, old.Fingerprint(), "owner", t0); err != nil {
		t.Fatal(err)
	}
	if err := st.RevokeMember(name, "owner", "identity lost; rejoin under a new identity", t0); err != nil {
		t.Fatal(err)
	}
	member, ok, err := st.GetMember(name)
	if err != nil || !ok || !member.Revoked || member.Confirmed {
		t.Fatalf("setup member = %+v ok=%v err=%v, want revoked unconfirmed", member, ok, err)
	}
	return old
}

func auditCount(t *testing.T, st *Store, kind, subject string) int {
	t.Helper()
	var n int
	if err := st.db.QueryRow(
		`SELECT COUNT(*) FROM audit WHERE kind = ? AND subject = ?`, kind, subject).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The one route back: a revoked name rejoins with new keys only on
// a live instant invite whose recorded expected fingerprint
// matches the announcement. Keys/fingerprint are replaced,
// revocation is lifted, confirmation is automatic, and the audit
// names the old and new fingerprints.
func TestRevokedRejoinInstantMatchingFingerprint(t *testing.T) {
	st, _ := openTemp(t)
	old := revokedMember(t, st, "reviewer-back", protocol.RoleReviewer)
	fresh := mustIdentity(t, "reviewer-back", protocol.RoleReviewer)
	issued := issueInstantInvite(t, st, "reviewer-back", protocol.RoleReviewer, fresh.Fingerprint(), t0)
	// Open work is keyed by name and inherited by the new identity;
	// the rejoin audit must say how much came back with the name.
	if _, err := st.db.Exec(
		`INSERT INTO tasks (task_id, title, mode, sensitivity, side_effect_class,
			state, assignee, assign_payload, created_at, updated_at)
		 VALUES ('inherited-1', 'open work', 'named', 'normal', 'repeatable',
			'stuck', 'reviewer-back', X'7B7D', ?, ?)`,
		nanos(t0), nanos(t0)); err != nil {
		t.Fatal(err)
	}

	member, err := st.JoinMember(joinPayload(fresh, issued.Secret), t0.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if member.Revoked || !member.Confirmed {
		t.Fatalf("rejoined member revoked=%v confirmed=%v, want active confirmed", member.Revoked, member.Confirmed)
	}
	if member.Fingerprint != fresh.Fingerprint() || member.Fingerprint == old.Fingerprint() {
		t.Fatalf("fingerprint = %s, want new %s (old %s)", member.Fingerprint, fresh.Fingerprint(), old.Fingerprint())
	}
	if member.CurrentRole != protocol.RoleReviewer || member.IdentityRole != protocol.RoleReviewer {
		t.Fatalf("roles = %s/%s, want reviewer", member.IdentityRole, member.CurrentRole)
	}
	if n := auditCount(t, st, "member.revoked_rejoined", "reviewer-back"); n != 1 {
		t.Fatalf("member.revoked_rejoined audit entries = %d, want 1", n)
	}
	var detail string
	if err := st.db.QueryRow(
		`SELECT detail FROM audit WHERE kind = 'member.revoked_rejoined' AND subject = 'reviewer-back'`).Scan(&detail); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{old.Fingerprint(), fresh.Fingerprint(), `"inherited_open_tasks":1`} {
		if !strings.Contains(detail, want) {
			t.Fatalf("revoked_rejoined audit detail %s missing fingerprint %s", detail, want)
		}
	}
	// The invite was consumed exactly once.
	if _, err := st.JoinMember(joinPayload(fresh, issued.Secret), t0.Add(2*time.Minute)); !errors.Is(err, protocol.ErrInviteUsed) {
		t.Fatalf("replayed invite err = %v, want ErrInviteUsed", err)
	}
}

// An ordinary invite never lifts a revocation, even for the same
// name and role, and is not consumed by the refusal.
func TestRevokedRejoinOrdinaryInviteRefused(t *testing.T) {
	st, _ := openTemp(t)
	revokedMember(t, st, "reviewer-back", protocol.RoleReviewer)
	fresh := mustIdentity(t, "reviewer-back", protocol.RoleReviewer)
	issued, err := issueInviteApproved(t, st, "reviewer-back", protocol.RoleReviewer, time.Hour, t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.JoinMember(joinPayload(fresh, issued.Secret), t0.Add(time.Minute)); !errors.Is(err, protocol.ErrRevokedMember) {
		t.Fatalf("ordinary-invite rejoin err = %v, want ErrRevokedMember", err)
	}
	member, ok, err := st.GetMember("reviewer-back")
	if err != nil || !ok || !member.Revoked {
		t.Fatalf("member after refusal = %+v ok=%v err=%v, want still revoked", member, ok, err)
	}
	var consumed int
	if err := st.db.QueryRow(
		`SELECT COUNT(*) FROM invites WHERE member = 'reviewer-back' AND consumed_at IS NOT NULL`).Scan(&consumed); err != nil {
		t.Fatal(err)
	}
	if consumed != 0 {
		t.Fatalf("refused rejoin consumed %d invites, want 0", consumed)
	}
}

// An instant invite with no recorded expectation never lifts a
// revocation: auto-confirm basis is required, not just instant.
func TestRevokedRejoinInstantWithoutExpectationRefused(t *testing.T) {
	st, _ := openTemp(t)
	revokedMember(t, st, "reviewer-back", protocol.RoleReviewer)
	fresh := mustIdentity(t, "reviewer-back", protocol.RoleReviewer)
	issued := issueInstantInvite(t, st, "reviewer-back", protocol.RoleReviewer, "", t0)
	if _, err := st.JoinMember(joinPayload(fresh, issued.Secret), t0.Add(time.Minute)); !errors.Is(err, protocol.ErrRevokedMember) {
		t.Fatalf("instant-no-expectation rejoin err = %v, want ErrRevokedMember", err)
	}
	member, _, err := st.GetMember("reviewer-back")
	if err != nil || !member.Revoked {
		t.Fatalf("member after refusal revoked=%v err=%v, want still revoked", member.Revoked, err)
	}
	// The same invite still works once the owner records the
	// fingerprint from the member's own reply.
	if err := st.ExpectInstantFingerprint("reviewer-back", fresh.Fingerprint(), "owner", t0.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	member, err = st.JoinMember(joinPayload(fresh, issued.Secret), t0.Add(3*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if member.Revoked || !member.Confirmed || member.Fingerprint != fresh.Fingerprint() {
		t.Fatalf("rejoined member = %+v, want active confirmed new fingerprint", member)
	}
}

// A recorded expectation that does not match the announcement is
// refused (impersonation guard) and consumes nothing; correcting
// the expectation lets the same invite complete the rejoin.
func TestRevokedRejoinFingerprintMismatchRefused(t *testing.T) {
	st, _ := openTemp(t)
	revokedMember(t, st, "reviewer-back", protocol.RoleReviewer)
	fresh := mustIdentity(t, "reviewer-back", protocol.RoleReviewer)
	impostor := mustIdentity(t, "reviewer-back", protocol.RoleReviewer)
	issued := issueInstantInvite(t, st, "reviewer-back", protocol.RoleReviewer, fresh.Fingerprint(), t0)
	if _, err := st.JoinMember(joinPayload(impostor, issued.Secret), t0.Add(time.Minute)); !errors.Is(err, ErrJoinRejected) {
		t.Fatalf("mismatched rejoin err = %v, want ErrJoinRejected", err)
	}
	member, _, err := st.GetMember("reviewer-back")
	if err != nil || !member.Revoked {
		t.Fatalf("member after mismatch revoked=%v err=%v, want still revoked", member.Revoked, err)
	}
	member, err = st.JoinMember(joinPayload(fresh, issued.Secret), t0.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if member.Revoked || !member.Confirmed || member.Fingerprint != fresh.Fingerprint() {
		t.Fatalf("rejoined member = %+v, want active confirmed new fingerprint", member)
	}
}
