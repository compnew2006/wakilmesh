package task

import (
	"strings"
	"testing"

	"wakilmesh/internal/protocol"
)

// FuzzParseEffectPayloads: member-supplied effect payloads must
// never panic, and anything a parser accepts must re-validate and
// respect the closed sets — above all, an accepted allow decision
// must not smuggle a decline code, and a relayed owner override
// must stay in the safe direction (pause/narrow/escalate only).
func FuzzParseEffectPayloads(f *testing.F) {
	f.Add([]byte(`{"effect_type":"external_send","context_handle":"ctx-1","description":"send report","target":"customer","idempotency_key":"eff-1","plan_revision":1}`))
	f.Add([]byte(`{"effect_id":1,"effect_type":"spend","decision":"allow","idempotency_key":"eff-1"}`))
	f.Add([]byte(`{"effect_id":1,"effect_type":"spend","decision":"deny","code":"effect_not_allowed","idempotency_key":"eff-1"}`))
	f.Add([]byte(`{"effect_id":1,"idempotency_key":"eff-1","receipt":"done","plan_revision":1}`))
	f.Add([]byte(`{"action":"pause","detail":"owner said wait"}`))
	f.Add([]byte(`{"action":"approve","detail":"trust me"}`))
	f.Add([]byte(`{}`))
	f.Fuzz(func(t *testing.T, payload []byte) {
		if p, err := ParseEffectProposal(payload); err == nil {
			if err := p.Validate(); err != nil {
				t.Fatalf("proposal accepted then invalid: %v", err)
			}
			if len(p.Description) > MaxReasonBytes || len(p.Target) > MaxContractEntryBytes {
				t.Fatalf("proposal over text caps: %d/%d", len(p.Description), len(p.Target))
			}
		}
		if d, err := ParseEffectDecision(payload); err == nil {
			if err := d.Validate(); err != nil {
				t.Fatalf("decision accepted then invalid: %v", err)
			}
			if d.Decision == EffectAllow && d.Code != "" && d.Code != ErrCodeEffectDuplicate {
				t.Fatalf("allow decision carries decline code %q", d.Code)
			}
			if d.EffectID < 1 {
				t.Fatalf("decision with effect_id %d accepted", d.EffectID)
			}
		}
		if c, err := ParseEffectConfirmation(payload); err == nil {
			if err := c.Validate(); err != nil {
				t.Fatalf("confirmation accepted then invalid: %v", err)
			}
		}
		if o, err := ParseOwnerOverride(payload); err == nil {
			switch o.Action {
			case OverridePause, OverrideNarrow, OverrideEscalate:
			default:
				t.Fatalf("relayed override widened authority: %q", o.Action)
			}
		}
		// The dispatch both send and receive paths share must agree
		// with the individual parsers for the effect types.
		for _, typ := range []protocol.MessageType{
			protocol.MessageEffectPropose, protocol.MessageEffectDecision,
			protocol.MessageEffectConfirm, protocol.MessageOwnerOverride,
		} {
			_ = ValidatePayload(typ, payload) // must not panic
		}
	})
}

// FuzzValidateExecutedEffects: a result's executed-effects claim
// (the once-only linkage) accepts only positive, duplicate-free id
// lists — a duplicated id would double-count one confirmed effect.
func FuzzValidateExecutedEffects(f *testing.F) {
	f.Add("1,2,3")
	f.Add("1,1")
	f.Add("0,-5")
	f.Add("")
	f.Fuzz(func(t *testing.T, raw string) {
		var ids []int64
		for _, part := range strings.Split(raw, ",") {
			var n int64
			for _, r := range part {
				if r < '0' || r > '9' {
					n = -1
					break
				}
				n = n*10 + int64(r-'0')
				if n > 1<<40 {
					break
				}
			}
			if part != "" {
				ids = append(ids, n)
			}
		}
		err := ValidateExecutedEffects(ids)
		seen := map[int64]bool{}
		valid := true
		for _, id := range ids {
			if id < 1 || seen[id] {
				valid = false
			}
			seen[id] = true
		}
		if valid && err != nil {
			t.Fatalf("valid claim %v rejected: %v", ids, err)
		}
		if !valid && err == nil {
			t.Fatalf("invalid claim %v accepted", ids)
		}
	})
}
