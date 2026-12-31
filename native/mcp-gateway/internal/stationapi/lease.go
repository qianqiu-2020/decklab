package stationapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationlease"
)

// In-flight operations use the terminal ID or a distinct value outside the
// terminal ID grammar. Leave stream empty for board-wide operations. This
// field never selects a cached proof or grants authority over a channel.
const (
	openTerminalStream = ":open"
	desktopStream      = ":desktop"
)

type operationKey struct {
	caller   [32]byte
	resource string
	channel  string
	name     string
	stream   string
}

func (key operationKey) crossesScope(other operationKey) bool {
	return key.caller == other.caller && key.resource == other.resource && (key.channel == "") != (other.channel == "")
}

type heldLease struct {
	proof      Object
	expired    Object // receipt identity only, never a token
	connection string
	expires    float64
	uncertain  bool
}

// Proofs are local to this server instance and the credential, never to a
// device selector or a user-supplied client ID. A different board never waits
// for a blocked side effect. Only the check and publish phases hold the mutex.
type writes struct {
	mu     sync.Mutex
	busy   map[operationKey]bool // present for a write, true for a lease mutation
	leases map[operationKey]heldLease
	now    func() time.Time
}

func (s *Session) operationKey(id string) operationKey {
	return s.leaseKey(id, "")
}
func (s *Session) leaseKey(serial, channel string) operationKey {
	return operationKey{caller: sha256.Sum256([]byte(s.authorization)), resource: serial, channel: channel}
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
		// Only bound the lifetime of an unacknowledged local write guard.
		// An exact release receipt or a fresh claim clears it immediately.
		if v.expires+time.Hour.Seconds() <= now {
			delete(w.leases, key)
		} else if v.proof != nil {
			v.expired = fields(v.proof, []string{"id", "generation"})
			v.proof = nil
			w.leases[key] = v
		}
	}
}
func (w *writes) try(key operationKey) (func(), error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.beginLocked(key, false)
}
func (w *writes) beginLease(key operationKey, recoverGeneration int64) (operationKey, func(), error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	// Resolve the generation and lock its cache entry together. A newer
	// claim must never be invalidated by a late recovery response.
	if recoverGeneration > 0 && stationlease.SharedChannel(key.channel) {
		key = w.recoveryKeyLocked(key, recoverGeneration)
	}
	unlock, err := w.beginLocked(key, true)
	return key, unlock, err
}
func (w *writes) beginLocked(key operationKey, lease bool) (func(), error) {
	if _, busy := w.busy[key]; busy {
		return nil, failure("busy", "Another MCP write is running on this device; wait for its result")
	}
	// A late board response must not replace a newer channel proof (or
	// vice versa). Independent channel replies cannot replace each other.
	for pending, mutating := range w.busy {
		if lease && mutating && key.crossesScope(pending) {
			return nil, failure("busy", "Wait for the pending lease response before changing scope")
		}
		// A pending input only blocks its own terminal or desktop stream
		// and operations that affect the whole attachment (e.g. close-all).
		if key.caller == pending.caller && key.resource == pending.resource && key.channel == "" && pending.channel == "" &&
			(key.stream == "" || pending.stream == "") {
			return nil, failure("busy", "Wait for the pending input or board operation")
		}
	}
	if w.busy == nil {
		w.busy = map[operationKey]bool{}
		w.leases = map[operationKey]heldLease{}
	}
	w.busy[key] = lease
	return sync.OnceFunc(func() { w.mu.Lock(); delete(w.busy, key); w.mu.Unlock() }), nil
}
func (w *writes) get(key operationKey) (heldLease, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.prune()
	v, ok := w.leases[key]
	return v, ok
}

// A read can arrive after a later claim. Only retire the expired or uncertain lease
// named by the collector's release receipt, never infer release from absence.
func (w *writes) confirmRelease(key operationKey, receipt Object) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	entry := w.leases[key]
	if _, busy := w.busy[key]; busy || (!entry.uncertain && entry.expired == nil) || !entry.matchesRelease(key, receipt) {
		return false
	}
	delete(w.leases, key)
	return true
}

func (v heldLease) matchesRelease(key operationKey, receipt Object) bool {
	identity := v.proof
	if identity == nil {
		identity = v.expired
	}
	return identity != nil && receipt["serial"] == key.resource && receipt["id"] == identity["id"] &&
		receipt["generation"] == identity["generation"]
}

func (w *writes) save(key operationKey, v heldLease) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if v.proof == nil && v.expires == 0 && !v.uncertain {
		delete(w.leases, key)
	} else {
		// A verified claim supersedes incompatible cache entries. In
		// particular an expired channel must not shadow a new board lease.
		if v.proof != nil && !v.uncertain {
			for k := range w.leases {
				if key.crossesScope(k) {
					delete(w.leases, k)
				}
			}
		}
		w.leases[key] = v
	}
}

func proofValid(m Object) bool {
	n, valid := number64(m, "generation")
	return (len(m) == 3 && !has(m, "channel") || len(m) == 4 && stationlease.ValidChannel(str(m, "channel"))) &&
		str(m, "id") != "" && str(m, "token") != "" && valid && n >= 1
}
func requestedChannel(args Object) (string, error) {
	if !has(args, "channel") {
		return "", nil
	}
	channel := str(args, "channel")
	if !stationlease.ValidChannel(channel) {
		return "", failure("invalid-argument", "Use serial, adb or ssh for channel, or omit it for the whole board")
	}
	return channel, nil
}
func requestedSession(args Object, channel string) (string, error) {
	name := str(args, "session_name")
	if has(args, "session_name") && !stationlease.ValidSessionName(channel, name) {
		return "", failure("invalid-argument", "session_name requires adb or ssh and a public label of 1 to 64 letters, digits, dots, underscores or hyphens, beginning with a letter or digit")
	}
	return name, nil
}

// Recovery identifies a public generation, which can belong to another
// caller. Never evict this caller's default session when recovering a peer.
func (w *writes) recoveryKeyLocked(key operationKey, generation int64) operationKey {
	for k, entry := range w.leases {
		if k.caller == key.caller && k.resource == key.resource && k.channel == key.channel {
			if n, ok := number64(entry.proof, "generation"); ok && n == generation {
				return k
			}
		}
	}
	key.name = ":recovery" // outside the public name alphabet
	return key
}

func channelContract(caps Object, channel string) error {
	c := obj(obj(caps, "execution_lease"), "channel_lease")
	if c["version"] != json.Number("1") || c["scope"] != "channel" || c["bound_to"] != "connection_id" ||
		c["commands_only"] != true || !slices.Contains(list(c, "channels"), any(channel)) {
		return failure("unsupported-contract", "Server does not advertise command leases for this channel")
	}
	if stationlease.SharedChannel(channel) && (c["session_parameter"] != "session_name" || !slices.Contains(list(c, "parallel_channels"), any(channel))) {
		return failure("unsupported-contract", "Server does not advertise independent sessions on this channel")
	}
	return nil
}

func (s *Session) leaseContract(ctx context.Context, channel string) error {
	cap, f := s.read(ctx, "/api/capabilities", nil)
	if f != nil {
		return f
	}
	if err := ValidateContract(cap, ""); err != nil {
		return err
	}
	lease := obj(cap, "execution_lease")
	if lease["supported"] != true || lease["resource"] != "board" || lease["scope"] != "collector" {
		return failure("unsupported-contract", "Server does not advertise board execution leases")
	}
	if channel != "" {
		return channelContract(cap, channel)
	}
	return nil
}
func leaseUnknown() error {
	return failure("lease-unconfirmed", "Board lease receipt is unconfirmed; inspect public ownership before another write")
}
func leaseResult(result Object, a Attachment, key operationKey, prior Object, now float64) (heldLease, error) {
	channel := key.channel
	owner, proof := obj(result, "input_owner"), obj(result, "execution_lease")
	until, _ := owner["expires"].(json.Number)
	expires, e := until.Float64()
	scope, connection := "board", ""
	if channel != "" {
		scope, connection = "channel", a.Connection
		if connection == "" || owner["connection_id"] != connection || owner["channel"] != channel || result["channel"] != channel {
			return heldLease{}, leaseUnknown()
		}
	}
	if result["ok"] != true || owner["scope"] != scope || owner["serial"] != a.Serial || owner["state"] != "active" ||
		str(proof, "channel") != channel || str(owner, "session_name") != key.name ||
		!proofValid(proof) || owner["id"] != proof["id"] || owner["generation"] != proof["generation"] ||
		prior != nil && (prior["id"] != proof["id"] || prior["generation"] != proof["generation"]) ||
		e != nil || math.IsNaN(expires) || math.IsInf(expires, 0) || expires <= now {
		return heldLease{}, leaseUnknown()
	}
	return heldLease{proof: proof, connection: connection, expires: expires}, nil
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
	channel, e := requestedChannel(args)
	if e != nil {
		return nil, e
	}
	w, key := &s.server.writes, s.leaseKey(a.Serial, channel)
	key.name, e = requestedSession(args, channel)
	if e != nil {
		return nil, e
	}
	var recoverGeneration int64
	if action == "recover_board_lease" {
		if key.name != "" {
			return nil, failure("invalid-argument", "Recover by channel and expected_generation only")
		}
		generation, ok := number64(args, "expected_generation")
		if !ok || generation < 1 {
			return nil, errors.New("Recovery requires the observed lease generation from get_input_owner")
		}
		recoverGeneration = generation
	}
	key, unlock, e := w.beginLease(key, recoverGeneration)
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
	if channel != "" {
		data["scope"], data["channel"] = "channel", channel
		// Never let an older server interpret a scoped operation as a
		// whole-board release or a serial-input handoff.
		if action != "claim_board" {
			if err := s.leaseContract(ctx, channel); err != nil {
				return nil, err
			}
		}
	}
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
		others := obj(owner, "channel_owners")
		if owner["input_owner"] != nil || channel == "" && len(others) > 0 || channel == "serial" && others[channel] != nil {
			return nil, failure("lease-proof-unavailable", "Board already has input ownership; missing lease proof requires inspection or recovery")
		}
		if err := s.leaseContract(ctx, channel); err != nil {
			return nil, err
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
		if key.name != "" {
			data["session_name"] = key.name
		}
	case "release_board", "renew_board":
		if prior.proof == nil {
			return nil, failure("lease-proof-unavailable", "MCP has no usable lease proof; check get_input_owner and claim again if free")
		}
		if action == "renew_board" {
			path = "/api/input-renew"
			data["ttl"] = ttl
			if channel == "" {
				delete(data, "scope")
			} else if prior.connection == "" || a.Connection != prior.connection {
				return nil, errors.New(staleConnection)
			} else {
				data["connection_id"] = prior.connection
			}
		} else if args["process_stopped_confirmed"] == true {
			reason := str(args, "reason")
			if strings.TrimSpace(reason) == "" || len(reason) > 2048 {
				return nil, errors.New("Recovery release requires a nonempty reason of at most 2048 UTF-8 bytes")
			}
			data["process_stopped_confirmed"], data["reason"] = true, reason
		}
		data["execution_lease"] = prior.proof
	case "recover_board_lease":
		reason, e := recoveryReason(args)
		if e != nil {
			return nil, e
		}
		data["expected_generation"], data["process_stopped_confirmed"], data["reason"] = recoverGeneration, true, reason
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
		receipt := obj(result, "released_lease")
		safe, e := publicOwner(result)
		if e != nil || result["ok"] != true || result["input_owner"] != nil || str(result, "channel") != channel ||
			has(result, "released_lease") && (action != "release_board" || !prior.matchesRelease(key, receipt)) {
			if exists {
				prior.uncertain = true
				w.save(key, prior)
			}
			return nil, leaseUnknown()
		}
		if receipt != nil {
			safe["released_lease"] = fields(receipt, []string{"serial", "id", "generation"})
		}
		w.save(key, heldLease{})
		return safe, nil
	}
	next, e := leaseResult(result, a, key, prior.proof, w.clock())
	if e != nil {
		if action != "claim_board" {
			prior.uncertain = true
			w.save(key, prior)
		}
		return nil, e
	}
	w.save(key, next)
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
	return s.write(a, args, "", "", true)
}

func (s *Session) write(a Attachment, args Object, channel, stream string, requireActive bool) (*Session, func(), error) {
	name, err := requestedSession(args, channel)
	if err != nil {
		return nil, nil, err
	}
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
	if channel != "" && a.Serial != "" {
		scoped := s.leaseKey(id, channel)
		scoped.name = name
		if _, ok := w.get(scoped); ok || name != "" || str(obj(args, "execution_lease"), "channel") != "" {
			key = scoped
		}
	}
	if name != "" && (key.name == "" || args["execution_lease"] != nil) {
		return nil, nil, failure("invalid-argument", "A named session requires an identified board and its cached proof")
	}
	pending := key
	pending.stream = stream
	unlock, e := w.try(pending)
	if e != nil {
		return nil, nil, e
	}
	v, err := s.authorizedKey(a, args, requireActive, key)
	if err != nil {
		unlock()
		return nil, nil, err
	}
	return v, unlock, nil
}

func (s *Session) authorized(a Attachment, args Object, requireActive bool) (*Session, error) {
	return s.authorizedKey(a, args, requireActive, s.operationKey(a.Serial))
}
func (s *Session) authorizedKey(a Attachment, args Object, requireActive bool, key operationKey) (*Session, error) {
	proof := obj(args, "execution_lease")
	if args["execution_lease"] != nil && (!proofValid(proof) || str(proof, "channel") != key.channel) {
		return nil, failure("invalid-argument", "execution_lease requires id, generation and token")
	}
	if a.Serial != "" {
		if lease, ok := s.server.writes.get(key); ok {
			if lease.uncertain || lease.proof == nil {
				if requireActive {
					return nil, failure("lease-unconfirmed", "Board lease is unconfirmed or expired; check get_input_owner before claiming again")
				}
			} else if key.channel != "" && (lease.connection == "" || lease.connection != a.Connection) {
				return nil, errors.New(staleConnection)
			} else if proof == nil {
				proof = lease.proof
			}
		} else if key.name != "" {
			return nil, failure("lease-proof-unavailable", "No cached proof for this session_name; inspect the original claim")
		}
	}
	v := *s
	v.proof = proof
	return &v, nil
}
