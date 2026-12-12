package stationapi

import (
	"context"
	"errors"
	"strings"
	"sync"
)

// A scan is evidence of what this caller last saw, not permission to act.
// The collector independently checks live wiring and the supplied revision.
// Never cache a controller password or the original response here.
type scanKey struct{ caller, scan, revision string }
type binding struct {
	digest, serial, controller string
	number                     int
}
type scan struct {
	key   scanKey
	slots map[string]binding
}
type scans struct {
	mu     sync.Mutex
	values []scan
}

func (cache *scans) remember(caller string, result Object) {
	key := scanKey{caller, str(result, "scan"), str(result, "revision")}
	if key.scan == "" || key.revision == "" || key.caller == "" {
		return
	}
	slots := map[string]binding{}
	for _, item := range list(result, "slots") {
		row, _ := item.(Object)
		if name := str(row, "key"); row["present"] == true && slotKey.MatchString(name) {
			slots[name] = binding{str(row, "slot_digest"), str(row, "serial"), str(row, "name"), int(name[len(name)-1] - '0')}
		}
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	for i, old := range cache.values {
		if key == old.key {
			cache.values[i].slots = slots
			return
		}
	}
	if len(cache.values) >= 32 {
		cache.values = cache.values[1:]
	}
	cache.values = append(cache.values, scan{key, slots})
}

func (cache *scans) lookup(key scanKey, slot string) *binding {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	for _, entry := range cache.values {
		if entry.key != key {
			continue
		}
		b, ok := entry.slots[slot]
		if ok && strings.TrimSpace(b.digest) != "" && strings.TrimSpace(b.controller) != "" && strings.TrimSpace(b.serial) != "" {
			return &b
		}
		break
	}
	return nil
}

func (s *Session) ReadWiring(ctx context.Context, args Object) (Object, error) {
	if s.actor != "web" {
		return nil, errOwner
	}
	action := "discover"
	if args["live"] == false {
		action = "saved"
		if args["access_token"] != nil {
			return nil, errors.New("Omit access_token when reading saved wiring")
		}
	}
	payload := Object{"action": action, "origin": args["origin"], "controller": args["controller"], "revision": args["revision"]}
	if token := args["access_token"]; token != nil {
		payload["token"] = token
	}
	result, _, failure := s.command(ctx, "/api/control-slots", payload)
	if failure != nil {
		return nil, failure
	}
	if action == "discover" {
		s.server.scans.remember(s.caller, result)
	}
	return result, nil
}

func (s *Session) ListWiring(ctx context.Context, serial string) (Object, error) {
	if s.actor != "web" {
		return nil, errOwner
	}
	result, _, failure := s.command(ctx, "/api/control-slots", Object{"action": "list", "serial": serial})
	if failure != nil {
		return nil, failure
	}
	return result, nil
}
