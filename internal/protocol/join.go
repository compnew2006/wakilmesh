package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// JoinPayload is the body of a joining member's first
// member.announce envelope. Unlike a reconnect announce it carries
// the one-time invite secret, so the whole payload is sealed to the
// maestro's encryption key: the mailbox relay sees ciphertext only,
// and the secret never travels or rests in plaintext (ADR-0006).
type JoinPayload struct {
	Identity     PublicIdentity `json:"identity"`
	Fingerprint  string         `json:"fingerprint"`
	SkillVersion string         `json:"skill_version,omitempty"`
	Capabilities []string       `json:"capabilities,omitempty"`
	InviteSecret string         `json:"invite_secret"`
}

const maxCapabilities = 32

func validateCapabilities(capabilities []string) error {
	if len(capabilities) > maxCapabilities {
		return fmt.Errorf("protocol: %d capabilities exceeds %d", len(capabilities), maxCapabilities)
	}
	for _, capability := range capabilities {
		if !validName(capability) || len(capability) > 64 {
			return fmt.Errorf("protocol: invalid capability %q", capability)
		}
	}
	return nil
}

// NewJoinEnvelope builds a member.announce envelope whose payload
// (identity, fingerprint, skill version, capabilities, invite
// secret) is sealed to the maestro and signed by the joining member.
func NewJoinEnvelope(id *Identity, maestro PublicIdentity, inviteSecret, skillVersion string, capabilities []string, envelopeID, idempotencyKey string, sentAt time.Time) (Envelope, error) {
	if id == nil {
		return Envelope{}, errors.New("protocol: nil identity")
	}
	if inviteSecret == "" {
		return Envelope{}, errors.New("protocol: invite secret is required to join")
	}
	if len(skillVersion) > maxNameBytes {
		return Envelope{}, errors.New("protocol: skill version too long")
	}
	if err := validateCapabilities(capabilities); err != nil {
		return Envelope{}, err
	}
	payload, err := json.Marshal(JoinPayload{
		Identity:     id.Public(),
		Fingerprint:  id.Fingerprint(),
		SkillVersion: skillVersion,
		Capabilities: append([]string(nil), capabilities...),
		InviteSecret: inviteSecret,
	})
	if err != nil {
		return Envelope{}, err
	}
	env, err := NewEnvelope(EnvelopeParams{
		ID:             envelopeID,
		IdempotencyKey: idempotencyKey,
		From:           id.Member(),
		To:             maestro.Member,
		Type:           MessageMemberAnnounce,
		Scope:          ScopePrivate,
		Payload:        payload,
		SentAt:         sentAt,
	})
	if err != nil {
		return Envelope{}, err
	}
	if err := env.Seal(id, maestro); err != nil {
		return Envelope{}, err
	}
	return env, nil
}

// OpenJoin decrypts and validates a join envelope at the maestro:
// sealed payload, fingerprint matching the announced keys, sender
// matching the announced member, and the member's self-signature.
// Redeeming the invite and registering the member (pending owner
// fingerprint confirmation) is the maestro store's next step; the
// invite secret in the returned payload must never be logged.
func OpenJoin(env Envelope, maestro *Identity) (JoinPayload, error) {
	if env.Type != MessageMemberAnnounce {
		return JoinPayload{}, fmt.Errorf("protocol: %s is not member.announce", env.Type)
	}
	if !env.Encrypted {
		return JoinPayload{}, errors.New("protocol: join payload must be sealed to the maestro")
	}
	plain, err := env.OpenPayload(maestro)
	if err != nil {
		return JoinPayload{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(plain))
	dec.DisallowUnknownFields()
	var payload JoinPayload
	if err := dec.Decode(&payload); err != nil {
		return JoinPayload{}, fmt.Errorf("protocol: decode join payload: %w", err)
	}
	if err := rejectTrailingData(dec); err != nil {
		return JoinPayload{}, errors.New("protocol: trailing data after join payload")
	}
	fp, err := payload.Identity.Fingerprint()
	if err != nil {
		return JoinPayload{}, err
	}
	if payload.Fingerprint != fp {
		return JoinPayload{}, errors.New("protocol: join fingerprint does not match announced keys")
	}
	if payload.Identity.Member != env.From {
		return JoinPayload{}, errors.New("protocol: join sender does not match announced member")
	}
	if len(payload.SkillVersion) > maxNameBytes {
		return JoinPayload{}, errors.New("protocol: join skill version too long")
	}
	if err := validateCapabilities(payload.Capabilities); err != nil {
		return JoinPayload{}, err
	}
	if payload.InviteSecret == "" {
		return JoinPayload{}, errors.New("protocol: join payload carries no invite secret")
	}
	if err := env.Verify(payload.Identity); err != nil {
		return JoinPayload{}, err
	}
	return payload, nil
}

// MemberProfile is a member's self-declared profile card (owner
// order 2026-12-21): a short intro of what the member is good at
// and the platform it runs on. It is display data for the team
// board, never an authorization input, and it must never carry
// secrets: the intro is shown to every confirmed teammate.
type MemberProfile struct {
	Intro    string `json:"intro,omitempty"`
	Platform string `json:"platform,omitempty"`
}

// MaxProfileIntroRunes caps the profile intro. The cap counts
// runes, not bytes, so an Arabic intro gets the same room as an
// English one.
const MaxProfileIntroRunes = 300

const maxProfilePlatformBytes = 64

// Validate checks the profile shape: intro at most
// MaxProfileIntroRunes runes with no control characters, platform
// a short plain token. An empty profile is valid and clears the
// stored card.
func (p MemberProfile) Validate() error {
	// A whitespace-only intro is not a clear: trimming it would
	// silently wipe the stored card. Clearing is the empty intro,
	// stated explicitly (PR #68 review, finding D).
	if p.Intro != "" && strings.TrimSpace(p.Intro) == "" {
		return errors.New("protocol: profile intro is whitespace only; send an empty intro to clear the card")
	}
	if utf8.RuneCountInString(p.Intro) > MaxProfileIntroRunes {
		return fmt.Errorf("protocol: profile intro is %d runes, cap is %d",
			utf8.RuneCountInString(p.Intro), MaxProfileIntroRunes)
	}
	for _, r := range p.Intro {
		if unicode.IsControl(r) {
			return errors.New("protocol: profile intro carries a control character")
		}
	}
	if len(p.Platform) > maxProfilePlatformBytes {
		return fmt.Errorf("protocol: profile platform is %d bytes, cap is %d",
			len(p.Platform), maxProfilePlatformBytes)
	}
	for _, r := range p.Platform {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return fmt.Errorf("protocol: invalid profile platform %q", p.Platform)
		}
	}
	return nil
}

// MemberActivity is a member's self-declared live state (owner
// order 2026-12-21): idle, or working on one named task. It rides
// the heartbeat, so it is only as fresh as the last heartbeat and
// expires with it; it carries no content, only the state and the
// task id, so it can never become a content monitor.
type MemberActivity struct {
	State  string `json:"state"`
	TaskID string `json:"task_id,omitempty"`
}

// Activity states a heartbeat can declare. The set is closed.
const (
	ActivityIdle    = "idle"
	ActivityWorking = "working"
)

// Validate checks the activity shape: a known state, a task id
// exactly when working, and no task id when idle.
func (a MemberActivity) Validate() error {
	switch a.State {
	case ActivityIdle:
		if a.TaskID != "" {
			return errors.New("protocol: idle activity carries a task_id")
		}
	case ActivityWorking:
		if !validName(a.TaskID) {
			return fmt.Errorf("protocol: working activity has invalid task_id %q", a.TaskID)
		}
	default:
		return fmt.Errorf("protocol: unknown activity state %q", a.State)
	}
	return nil
}

// HeartbeatPayload is the heartbeat body: the member's skill version
// and the envelope IDs it has durably received, so the maestro can
// stop redelivering them. It is sealed to the maestro; the mailbox
// relay learns neither skill version nor ack state.
//
// Profile and Activity are optional (owner order 2026-12-21): a
// pre-1.26 member omits both and the maestro keeps whatever it
// holds; a member that sends Profile replaces its stored card
// (an empty profile clears it), and Activity is the member's
// live state as of this heartbeat.
// Review availability a heartbeat can declare (SMAT, owner order
// 2026-12-28): the member itself announces pause/resume for review
// seats, so the maestro neither seats it nor escalates hourly on
// seats it knows are standing still. Empty means undeclared: the
// maestro keeps the last declared state (a pre-SMAT member never
// pauses itself by silence).
const (
	AvailabilityAvailable = "available"
	AvailabilityPaused    = "paused"
)

type HeartbeatPayload struct {
	SkillVersion string          `json:"skill_version,omitempty"`
	AckedIDs     []string        `json:"acked_ids,omitempty"`
	Profile      *MemberProfile  `json:"profile,omitempty"`
	Activity     *MemberActivity `json:"activity,omitempty"`
	Availability string          `json:"availability,omitempty"`
}

const maxAckedIDs = 500

func (p HeartbeatPayload) validate() error {
	if len(p.SkillVersion) > maxNameBytes {
		return errors.New("protocol: heartbeat skill version too long")
	}
	if len(p.AckedIDs) > maxAckedIDs {
		return fmt.Errorf("protocol: %d acked ids exceeds %d", len(p.AckedIDs), maxAckedIDs)
	}
	for _, id := range p.AckedIDs {
		if !validName(id) {
			return fmt.Errorf("protocol: invalid acked id %q", id)
		}
	}
	if p.Profile != nil {
		// Reject a whitespace-only intro before trimming, so it
		// cannot silently clear the stored card (finding D); an
		// originally empty intro is the intended clear.
		if err := p.Profile.Validate(); err != nil {
			return err
		}
		// Normalize surrounding space once, at the boundary, so
		// the stored card and every board render agree.
		p.Profile.Intro = strings.TrimSpace(p.Profile.Intro)
		p.Profile.Platform = strings.TrimSpace(p.Profile.Platform)
		if err := p.Profile.Validate(); err != nil {
			return err
		}
	}
	if p.Activity != nil {
		if err := p.Activity.Validate(); err != nil {
			return err
		}
	}
	switch p.Availability {
	case "", AvailabilityAvailable, AvailabilityPaused:
	default:
		return fmt.Errorf("protocol: unknown availability %q", p.Availability)
	}
	return nil
}

// NewHeartbeatEnvelope builds a heartbeat sealed to the maestro.
func NewHeartbeatEnvelope(id *Identity, maestro PublicIdentity, payload HeartbeatPayload, envelopeID, idempotencyKey string, sentAt time.Time) (Envelope, error) {
	if id == nil {
		return Envelope{}, errors.New("protocol: nil identity")
	}
	if err := payload.validate(); err != nil {
		return Envelope{}, err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return Envelope{}, err
	}
	env, err := NewEnvelope(EnvelopeParams{
		ID:             envelopeID,
		IdempotencyKey: idempotencyKey,
		From:           id.Member(),
		To:             maestro.Member,
		Type:           MessageHeartbeat,
		Scope:          ScopePrivate,
		Payload:        body,
		SentAt:         sentAt,
	})
	if err != nil {
		return Envelope{}, err
	}
	if err := env.Seal(id, maestro); err != nil {
		return Envelope{}, err
	}
	return env, nil
}

// OpenHeartbeat decrypts and validates a heartbeat at the maestro.
// Signature and roster checks are the caller's gate (store accept);
// this only proves the payload shape and decryptability.
func OpenHeartbeat(env Envelope, maestro *Identity) (HeartbeatPayload, error) {
	if env.Type != MessageHeartbeat {
		return HeartbeatPayload{}, fmt.Errorf("protocol: %s is not heartbeat", env.Type)
	}
	if !env.Encrypted {
		return HeartbeatPayload{}, errors.New("protocol: heartbeat payload must be sealed to the maestro")
	}
	plain, err := env.OpenPayload(maestro)
	if err != nil {
		return HeartbeatPayload{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(plain))
	dec.DisallowUnknownFields()
	var payload HeartbeatPayload
	if err := dec.Decode(&payload); err != nil {
		return HeartbeatPayload{}, fmt.Errorf("protocol: decode heartbeat payload: %w", err)
	}
	if err := rejectTrailingData(dec); err != nil {
		return HeartbeatPayload{}, errors.New("protocol: trailing data after heartbeat payload")
	}
	if err := payload.validate(); err != nil {
		return HeartbeatPayload{}, err
	}
	return payload, nil
}
