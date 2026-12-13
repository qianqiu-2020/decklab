package stationapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"sync"
	"time"
)

type operationKey struct {
	caller   [32]byte
	resource string
}

type heldLease struct {
	proof     Object
	expires   float64
	uncertain bool
}

// Proofs are local to this server instance and the credential, never to a
// device selector or a user-supplied client ID. A different board never waits
// for a blocked side effect. Only the check and publish phases hold the mutex.
type writes struct {
	mu     sync.Mutex
	busy   map[operationKey]bool
	leases map[operationKey]heldLease
	now    func() time.Time
}

func (s *Session) operationKey(id string) operationKey {
	return operationKey{sha256.Sum256([]byte(s.authorization)), id}
}
func (w *writes) clock() float64 {
	t := time.Now()
	if w.now != nil {
		t = w.now()
	}
	return float64(t.Unix()) + float64(t.Nanosecond())/1e9
}
func (w *writes) prune() {
	now := w.clock()
	for key, v := range w.leases {
		// A lost renewal response may have extended the lease. Preserve its
		// original proof for explicit reconciliation, never for ordinary writes.
		if v.uncertain || v.expires > now {
			continue
		}
		if v.expires+3600 <= now {
			delete(w.leases, key)
		} else if v.proof != nil {
			v.proof = nil
			w.leases[key] = v
		}
	}
}
func (w *writes) try(key operationKey) (func(), error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.busy[key] {
		return nil, failure("busy", "Another MCP write is running on this device; wait for its result")
	}
	if w.busy == nil {
		w.busy = map[operationKey]bool{}
		w.leases = map[operationKey]heldLease{}
	}
	w.busy[key] = true
	return sync.OnceFunc(func() { w.mu.Lock(); delete(w.busy, key); w.mu.Unlock() }), nil
}
func (w *writes) get(key operationKey) (heldLease, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.prune()
	v, ok := w.leases[key]
	return v, ok
}
func (w *writes) save(key operationKey, v heldLease) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if v.proof == nil && v.expires == 0 && !v.uncertain {
		delete(w.leases, key)
	} else {
		w.leases[key] = v
	}
}

func proofValid(m Object) bool {
	n, valid := number64(m, "generation")
	return len(m) == 3 && str(m, "id") != "" && str(m, "token") != "" && valid && n >= 1
}
func leaseUnknown() error {
	return failure("lease-unconfirmed", "Board lease receipt is unconfirmed; inspect public ownership before another write")
}
func leaseResult(result Object, a Attachment, prior Object, now float64) (heldLease, error) {
	owner, proof := obj(result, "input_owner"), obj(result, "execution_lease")
	until, _ := owner["expires"].(json.Number)
	expires, e := until.Float64()
	if result["ok"] != true || owner["scope"] != "board" || owner["serial"] != a.Serial || owner["state"] != "active" ||
		!proofValid(proof) || owner["id"] != proof["id"] || owner["generation"] != proof["generation"] ||
		prior != nil && (prior["id"] != proof["id"] || prior["generation"] != proof["generation"]) ||
		e != nil || math.IsNaN(expires) || math.IsInf(expires, 0) || expires <= now {
		return heldLease{}, leaseUnknown()
	}
	return heldLease{proof: proof, expires: expires}, nil
}
func recoveryReason(args Object) (string, error) {
	reason := str(args, "reason")
	if args["process_stopped_confirmed"] != true || strings.TrimSpace(reason) == "" || len(reason) > 2048 || strings.IndexFunc(reason, func(r rune) bool { return r < 32 }) >= 0 {
		return "", errors.New("Recovery requires a stopped confirmation and the operator’s reason")
	}
	return strings.TrimSpace(reason), nil
}

// Lease never returns proof material. Failure to obtain an authoritative
// response leaves release/renew in an explicit, non-writable state.
func (s *Session) Lease(ctx context.Context, a Attachment, action string, args Object) (Object, error) {
	if a.Serial == "" || a.Key == "" {
		return nil, errors.New("A board lease requires an identified board")
	}
	w, key := &s.server.writes, s.operationKey(a.Serial)
	unlock, e := w.try(key)
	if e != nil {
		return nil, e
	}
	defer unlock()
	prior, exists := w.get(key)
	ttl, e := integer(args, "ttl", 300, 30, 3600)
	if e != nil {
		return nil, e
	}
	path := "/api/input-release"
	data := Object{"scope": "board"}
	switch action {
	case "claim_board":
		if a.Connection == "" {
			return nil, errors.New("Select an identified board and connection before claiming it")
		}
		if exists && prior.proof != nil {
			return nil, failure("lease-unconfirmed", "This caller already has a board lease; renew or recover the original lease")
		}
		owner, e := s.InputOwner(ctx, a, nil)
		if e != nil {
			return nil, e
		}
		if owner["input_owner"] != nil {
			return nil, failure("lease-proof-unavailable", "Board already has input ownership; missing lease proof requires inspection or recovery")
		}
		cap, f := s.read(ctx, "/api/capabilities", nil)
		if f != nil {
			return nil, f
		}
		if e := ValidateContract(cap, ""); e != nil {
			return nil, e
		}
		lease := obj(cap, "execution_lease")
		if lease["supported"] != true || lease["resource"] != "board" || lease["scope"] != "collector" {
			return nil, failure("unsupported-contract", "Server does not advertise board execution leases")
		}
		w.mu.Lock()
		w.prune()
		if _, held := w.leases[key]; !held && len(w.leases) >= 128 {
			w.mu.Unlock()
			return nil, failure("lease-cache-full", "MCP lease credential cache is full; release existing leases first")
		}
		// Reserve before dispatch so simultaneous claims cannot overflow the cache.
		w.leases[key] = heldLease{expires: w.clock()}
		w.mu.Unlock()
		path = "/api/input-claim"
		data["ttl"] = ttl
	case "release_board", "renew_board":
		if prior.proof == nil {
			return nil, failure("lease-proof-unavailable", "MCP has no usable lease proof; inspect public ownership and recover the original lease")
		}
		if action == "renew_board" {
			path = "/api/input-renew"
			data = Object{"ttl": ttl}
		} else if args["process_stopped_confirmed"] == true {
			reason := str(args, "reason")
			if strings.TrimSpace(reason) == "" || len(reason) > 2048 {
				return nil, errors.New("Recovery release requires a nonempty reason of at most 2048 UTF-8 bytes")
			}
			data["process_stopped_confirmed"], data["reason"] = true, reason
		}
		data["execution_lease"] = prior.proof
	case "recover_board_lease":
		generation, ok := number64(args, "expected_generation")
		if !ok || generation < 1 {
			return nil, errors.New("Recovery requires the observed lease generation from get_input_owner")
		}
		reason, e := recoveryReason(args)
		if e != nil {
			return nil, e
		}
		data["expected_generation"], data["process_stopped_confirmed"], data["reason"] = generation, true, reason
	default:
		return nil, errors.New("invalid lease operation")
	}
	result, e := s.Post(ctx, a, path, data)
	if e != nil {
		var f *Failure
		if errors.As(e, &f) && (!f.Attempted || f.Status >= 400 && f.Status < 500 && f.Status != 408) {
			if action == "claim_board" {
				w.save(key, prior)
			}
			return nil, e
		}
		if action != "claim_board" && exists {
			prior.uncertain = true
			w.save(key, prior)
		}
		return nil, leaseUnknown()
	}
	if path == "/api/input-release" {
		if result["ok"] != true || !has(result, "input_owner") || result["input_owner"] != nil {
			if exists {
				prior.uncertain = true
				w.save(key, prior)
			}
			return nil, leaseUnknown()
		}
		w.save(key, heldLease{})
	} else {
		next, e := leaseResult(result, a, prior.proof, w.clock())
		if e != nil {
			if action != "claim_board" {
				prior.uncertain = true
				w.save(key, prior)
			}
			return nil, e
		}
		w.save(key, next)
	}
	return publicOwner(result)
}

// Write returns a private session copy, so no proof can cross calls or
// credentials. The caller holds the operation until its last observation.
func (s *Session) hasCachedLease() bool {
	w := &s.server.writes
	w.mu.Lock()
	defer w.mu.Unlock()
	w.prune()
	sample := s.operationKey("")
	for k := range w.leases {
		if k.caller == sample.caller {
			return true
		}
	}
	return false
}
func (s *Session) Write(a Attachment, args Object) (*Session, func(), error) {
	if e := a.Current(args); e != nil {
		return nil, nil, e
	}
	if a.Serial == "" && str(args, "connection_id") == "" {
		return nil, nil, failure("connection-required", "Unidentified connections require connection_id from list_devices")
	}
	id := a.Serial
	if id == "" {
		id = a.Connection
	}
	w, key := &s.server.writes, s.operationKey(id)
	unlock, e := w.try(key)
	if e != nil {
		return nil, nil, e
	}
	v, err := s.authorized(a, args, true)
	if err != nil {
		unlock()
		return nil, nil, err
	}
	return v, unlock, nil
}

func (s *Session) authorized(a Attachment, args Object, requireActive bool) (*Session, error) {
	proof := obj(args, "execution_lease")
	if args["execution_lease"] != nil && !proofValid(proof) {
		return nil, failure("invalid-argument", "execution_lease requires id, generation and token")
	}
	if a.Serial != "" {
		if lease, ok := s.server.writes.get(s.operationKey(a.Serial)); ok {
			if lease.uncertain || lease.proof == nil {
				if requireActive {
					return nil, failure("lease-unconfirmed", "Board lease is unconfirmed or expired; inspect ownership and renew or recover it")
				}
			} else if proof == nil {
				proof = lease.proof
			}
		}
	}
	v := *s
	v.proof = proof
	return &v, nil
}
