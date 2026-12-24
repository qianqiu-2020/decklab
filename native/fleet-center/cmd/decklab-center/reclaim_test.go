package main

import (
	"path/filepath"
	"strings"
	"testing"

	"decklab/fleet-center/internal/store"
)

func TestReclaimStationNameCLI(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "center.sqlite3")
	db, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	t.Setenv("DECKLAB_STATION_DNS_ZONE", "Stations.Example.Test.")
	const zone = "stations.example.test"
	first, next := strings.Repeat("a", 43), strings.Repeat("b", 43)
	id, err := db.SelfEnroll(ctx, "test", first, "desk-one", "192.0.2.2", zone)
	if err != nil {
		t.Fatal(err)
	}
	base := []string{"--db", path, "reclaim-station-name", id, "--project", "test", "--name", "desk-one"}
	if err := run(append(base, "--apply")); err == nil {
		t.Fatal("missing heartbeat accepted")
	}
	args := append(base, "--last-seen", "0")
	if err := run(append(args, "--apply")); err == nil {
		t.Fatal("new registration treated as offline")
	}
	if err := db.RevokeNode(ctx, id); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DECKLAB_STATION_CA_CHAIN", "")
	for _, digest := range []string{"", "bad", strings.Repeat("0", 64)} {
		if err := run(append(args, "--withdrawn-domain-crl", digest, "--apply")); err == nil {
			t.Fatal("invalid or unverified digest fell through to ordinary retirement")
		}
	}
	if err := run(args); err != nil {
		t.Fatal(err)
	}
	if err := run(append(args, "--apply")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SelfEnroll(ctx, "test", next, "desk-one", "192.0.2.3", zone); err != nil {
		t.Fatal(err)
	}
	if err := run(args); err != nil {
		t.Fatal(err)
	}
	if err := db.AuthenticateStation(ctx, next); err != nil {
		t.Fatal(err)
	}
}
