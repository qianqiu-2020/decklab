package stationlease

import (
	"encoding/json"
	"testing"
)

func TestIssuedLeaseAndCenterDeadline(t *testing.T) {
	local, err := evaluate(request{Action: "claim", Now: 100, TTL: 30})
	if err != nil || local.Code != "issued" || local.Proof == nil || local.Proof.Generation != 1 ||
		len(local.Proof.ID) != 32 || len(local.Proof.Token) != 43 || local.Expires != 130 ||
		local.TokenHash != tokenHash(local.Proof.Token) {
		t.Fatalf("invalid local issuance, code %q: %v", local.Code, err)
	}
	grant := allocation{ID: "fixture-id", Token: "fixture-token", ExpiresBefore: 111}
	row := owner{State: "released", Generation: 2}
	request := request{Action: "claim", Owner: &row, Now: 100, TTL: 30, Allocation: &grant}
	center, err := evaluate(request)
	if err != nil || center.Proof == nil || center.Proof.ID != grant.ID || center.Proof.Generation != 3 || center.Expires != 111 {
		t.Fatalf("invalid center issuance, code %q: %v", center.Code, err)
	}
	request.Now = 111
	if expired, err := evaluate(request); err != nil || expired.Code != "not-issued" || expired.Proof != nil {
		t.Fatalf("expired allocation was issued: %v", err)
	}
	row.State = "recovery"
	if occupied, err := evaluate(request); err != nil || occupied.Code != "input-owned" {
		t.Fatalf("recovery was not fenced: %v", err)
	}
}

func TestLeaseAuthorizationAndFencing(t *testing.T) {
	valid := proof{ID: "id", Generation: 5, Token: "fixture"}
	stale := proof{ID: "id", Generation: 4, Token: "fixture"}
	wrong := proof{ID: "id", Generation: 5, Token: "other"}
	for _, tc := range []struct {
		name, action, state, client, want string
		p                                 *proof
		stopped                           bool
	}{
		{"read free", "check", "released", "page", "allow", nil, false},
		{"old proof on released board", "check", "released", "page", "stale-lease", &valid, false},
		{"wrong token", "check", "active", "page", "input-owned", &wrong, false},
		{"wrong window", "check", "active", "different", "input-owned", &valid, false},
		{"correct owner", "check", "active", "page", "allow", &valid, false},
		{"fenced owner", "check", "recovery", "page", "lease-recovery", &valid, false},
		{"stale renewal", "renew", "active", "page", "stale-lease", &stale, false},
		{"fenced renewal", "renew", "recovery", "page", "stale-lease", &valid, false},
		{"valid renewal", "renew", "active", "page", "allow", &valid, false},
		{"duplicate release", "release", "released", "page", "already-released", &valid, false},
		{"uncertain release", "release", "recovery", "page", "lease-recovery", &valid, false},
		{"checked release", "release", "recovery", "page", "allow", &valid, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := owner{ID: valid.ID, Actor: "web", Client: "page", Generation: valid.Generation,
				TokenHash: tokenHash(valid.Token), State: tc.state}
			got, err := evaluate(request{Action: tc.action, Owner: &row, Actor: "web", Client: tc.client,
				Proof: tc.p, Now: 10, TTL: 30, Stopped: tc.stopped})
			if err != nil || got.Code != tc.want {
				t.Fatalf("code %q, want %q: %v", got.Code, tc.want, err)
			}
			if tc.action == "renew" && tc.want == "allow" && got.Expires != 40 {
				t.Fatalf("invalid renewed deadline: %v", got.Expires)
			}
		})
	}
}

func TestMalformedWireRequestDoesNotEchoInput(t *testing.T) {
	_, err := Evaluate(json.RawMessage(`{"proof":{"generation":"private fixture"}}`))
	if err == nil || err.Error() != "invalid board lease request" {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestCenterProofCanAuthorizeAttributedInputWithoutChangingOwnership(t *testing.T) {
	p := proof{ID: "fixture-id", Generation: 4, Token: "fixture-token", Delegate: "shared-agent/aabbccddeeff0011"}
	owner := owner{ID: p.ID, Generation: p.Generation, TokenHash: tokenHash(p.Token), State: "active", Actor: "fleet/group/fixture"}
	for _, tc := range []struct{ action, actor, state, want string }{
		{"check", p.Delegate, "active", "allow"},
		{"check", "shared-agent/ffeeddccbbaa0011", "active", "input-owned"},
		{"check", p.Delegate, "recovery", "lease-recovery"},
		{"check", p.Delegate, "released", "stale-lease"},
		{"renew", p.Delegate, "active", "stale-lease"},
		{"release", p.Delegate, "active", "stale-lease"},
	} {
		owner.State = tc.state
		got, err := evaluate(request{Action: tc.action, Actor: tc.actor, Owner: &owner, Proof: &p})
		if err != nil || got.Code != tc.want {
			t.Fatalf("%s as %s in %s: got %s, want %s (%v)", tc.action, tc.actor, tc.state, got.Code, tc.want, err)
		}
	}
	owner.Actor = "web"
	if got, _ := evaluate(request{Action: "check", Actor: p.Delegate, Owner: &owner, Proof: &p}); got.Code != "input-owned" {
		t.Fatalf("delegation must not apply to an ordinary local lease: %s", got.Code)
	}
}
