package protocol

import (
	"bytes"
	"testing"
)

// FuzzDecodeEnvelope: untrusted wire bytes must never panic, and
// anything Decode accepts must satisfy Validate, respect the size
// bounds, and round-trip through Encode/Decode unchanged in the
// fields that carry trust (sender, type, task, payload, signature).
func FuzzDecodeEnvelope(f *testing.F) {
	f.Add([]byte(`{"v":1,"id":"m1","idempotency_key":"k1","from":"alice","to":"maestro","type":"heartbeat","scope":"private","payload":"e30=","sent_at":"2026-12-25T00:00:00Z"}`))
	f.Add([]byte(`{"v":1,"id":"m2","idempotency_key":"k2","from":"alice","to":"bob","type":"effect.propose","task_id":"task:1","scope":"pairwise","payload":"e30=","sent_at":"2026-12-25T00:00:00Z"}`))
	f.Add([]byte(`{}`))
	f.Add([]byte(`{"v":2}`))
	f.Add([]byte("not json"))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, wire []byte) {
		env, err := Decode(wire)
		if err != nil {
			return
		}
		if len(wire) > MaxEnvelopeBytes {
			t.Fatalf("accepted %d wire bytes over cap %d", len(wire), MaxEnvelopeBytes)
		}
		if err := env.Validate(); err != nil {
			t.Fatalf("Decode accepted envelope Validate rejects: %v", err)
		}
		if len(env.Payload) > MaxPayloadBytes {
			t.Fatalf("payload %d over cap %d", len(env.Payload), MaxPayloadBytes)
		}
		if !env.Type.Valid() || !ValidMemberName(env.From) || !ValidMemberName(env.To) {
			t.Fatalf("accepted invalid type/name: %q %q %q", env.Type, env.From, env.To)
		}
		encoded, err := Encode(env)
		if err != nil {
			t.Fatalf("Encode of decoded envelope failed: %v", err)
		}
		again, err := Decode(encoded)
		if err != nil {
			t.Fatalf("re-Decode of encoded envelope failed: %v", err)
		}
		if again.From != env.From || again.To != env.To || again.Type != env.Type ||
			again.TaskID != env.TaskID || again.IdempotencyKey != env.IdempotencyKey ||
			!bytes.Equal(again.Payload, env.Payload) || !bytes.Equal(again.Signature, env.Signature) {
			t.Fatalf("round trip changed envelope:\n%+v\n%+v", env, again)
		}
	})
}

// FuzzReceiverRejectsForged: no fuzzed wire form may be accepted by
// a Receiver whose registry holds one real member — acceptance
// requires that member's signature, which fuzzing cannot forge.
// This is the approval-bypass property at the envelope gate:
// malformed or unsigned mail never burns an idempotency key either,
// so a second identical attempt must fail the same way.
func FuzzReceiverRejectsForged(f *testing.F) {
	id, err := GenerateIdentity("alice", RoleWorker)
	if err != nil {
		f.Fatal(err)
	}
	registry := NewRegistry()
	if err := registry.Register(id.Public()); err != nil {
		f.Fatal(err)
	}
	f.Add([]byte(`{"v":1,"id":"m1","idempotency_key":"k1","from":"alice","to":"maestro","type":"heartbeat","scope":"private","payload":"e30=","sent_at":"2026-12-25T00:00:00Z"}`))
	f.Add([]byte(`{"v":1,"id":"m1","idempotency_key":"k1","from":"mallory","to":"maestro","type":"owner.override","scope":"private","payload":"e30=","sent_at":"2026-12-25T00:00:00Z"}`))
	f.Fuzz(func(t *testing.T, wire []byte) {
		env, err := Decode(wire)
		if err != nil {
			return
		}
		receiver := NewReceiver(registry)
		for attempt := 0; attempt < 2; attempt++ {
			if dup, err := receiver.Accept(env); err == nil {
				t.Fatalf("attempt %d accepted forged envelope (dup=%v): %+v", attempt, dup, env)
			}
		}
		// Announce parsing must likewise never accept a fuzzed
		// envelope: it requires a self-signature over the keys.
		if _, err := ParseAnnounce(env); err == nil {
			t.Fatalf("ParseAnnounce accepted forged envelope: %+v", env)
		}
	})
}
