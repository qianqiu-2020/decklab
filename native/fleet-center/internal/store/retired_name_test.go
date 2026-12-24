package store

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

const (
	nameZone   = "stations.example.test"
	deskDomain = "desk-one." + nameZone
	deskIP     = "192.0.2.7"
)

type testNameIssuer struct{}

func (testNameIssuer) Allowed(string) bool        { return true }
func (testNameIssuer) ChainPEM() (string, string) { return "", "" }
func (testNameIssuer) Issue(_ string, names []string, now time.Time) (Certificate, error) {
	return Certificate{Names: names, Chain: "sample", Expires: now.Add(48 * time.Hour).Unix()}, nil
}

func registeredDesk(t *testing.T) (*Store, *time.Time, string, string) {
	t.Helper()
	return registerDeskWith(t, testNameIssuer{})
}

func registerDeskWith(t *testing.T, issuer Issuer) (*Store, *time.Time, string, string) {
	t.Helper()
	ctx := t.Context()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	now := time.Unix(1800000000, 0)
	db.now = func() time.Time { return now }
	token := credential()
	node, err := db.SelfEnroll(ctx, "firmware", token, "desk-one", deskIP, nameZone)
	if err != nil {
		t.Fatal(err)
	}
	csr := "test"
	if _, err := db.StationCertificate(ctx, token, deskIP, StationPolicy{Zone: nameZone}, &csr, issuer); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Sync(ctx, token, "", stationInventory("board", "serial")); err != nil {
		t.Fatal(err)
	}
	return db, &now, token, node
}

func requireNameError(t *testing.T, err error, code string) {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) || e.Code != code {
		t.Fatalf("got %v, want %v", err, code)
	}
}

func TestReclaimAfterCertificateExpiry(t *testing.T) {
	for _, mode := range []string{"left", "revoked", "legacy", "renamed", "offline"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			db, now, old, id := registeredDesk(t)
			expires := now.Add(48 * time.Hour)
			var err error
			switch mode {
			case "left":
				err = db.Unenroll(ctx, old, id)
			case "revoked":
				err = db.RevokeNode(ctx, id)
			case "legacy":
				_, err = db.db.ExecContext(ctx, "UPDATE nodes SET revoked=1,paused=1 WHERE id=?", id)
			case "renamed":
				_, err = db.RenameSelfEnrolled(ctx, old, "other-desk", nameZone)
			}
			if err != nil {
				t.Fatal(err)
			}
			*now = expires.Add(-time.Second)
			next := credential()
			if mode != "left" {
				_, err := db.SelfEnroll(ctx, "firmware", next, "desk-one", deskIP, nameZone)
				requireNameError(t, err, "station-name-in-use")
			}
			*now = expires
			newID, err := db.SelfEnroll(ctx, "firmware", next, "desk-one", deskIP, nameZone)
			if mode == "offline" {
				requireNameError(t, err, "station-name-in-use")
				return
			}
			if err != nil || newID == id {
				t.Fatalf("new registration %q: %v", newID, err)
			}
			d, ok, err := db.StationAddresses(ctx, deskDomain)
			if err != nil || !ok || len(d) != 1 || d[0].String() != deskIP {
				t.Fatalf("DNS not restored on expiry: %v %v", d, err)
			}
		})
	}
}

func TestReassignedLabelGetsItsDomainOnlyAfterExpiry(t *testing.T) {
	ctx := t.Context()
	db, now, old, id := registeredDesk(t)
	expires := now.Add(48 * time.Hour)
	if err := db.Unenroll(ctx, old, id); err != nil {
		t.Fatal(err)
	}
	next := credential()
	nextID, err := db.SelfEnroll(ctx, "firmware", next, "desk-one", deskIP, nameZone)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.AssignCertificateNames(ctx, nextID, []string{deskDomain, deskIP}); err == nil {
		t.Fatal("operator overwrote protected DNS")
	}
	for _, at := range []time.Time{expires.Add(-time.Minute), expires, expires.Add(time.Hour)} {
		*now = at
		policy := StationPolicy{Zone: nameZone, Movable: true}
		got, err := db.StationCertificate(ctx, next, "192.0.2.9", policy, nil, testNameIssuer{})
		want := []string{"192.0.2.9"}
		if !at.Before(expires) {
			want = []string{deskDomain, "192.0.2.9"}
		}
		if err != nil || !slices.Equal(got.Names, want) {
			t.Fatalf("names=%v, want %v: %v", got.Names, want, err)
		}
		ips, ok, err := db.StationAddresses(ctx, deskDomain)
		if err != nil || ok == at.Before(expires) || ok && (len(ips) != 1 || ips[0].String() != "192.0.2.9") {
			t.Fatalf("wrong DNS: %v %v", ips, err)
		}
	}
}

func TestOperatorReclaimsOnlyLostIdentity(t *testing.T) {
	ctx := t.Context()
	db, now, old, id := registeredDesk(t)
	req := ReclaimRequest{NodeID: id, Project: "firmware", Name: "desk-one", Zone: nameZone, LastSeen: now.Unix(), Apply: true}
	_, err := db.ReclaimStationName(ctx, req)
	requireNameError(t, err, "station-not-confirmed-offline")
	expires := now.Add(48 * time.Hour)
	*now = now.Add(time.Hour)
	// Reinstalling under a temporary name moved only the IP. It didn't
	// authorize retirement of the original registration.
	other := credential()
	otherID, err := db.SelfEnroll(ctx, req.Project, other, "temporary", deskIP, nameZone)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.RenameSelfEnrolled(ctx, other, req.Name, nameZone); err == nil {
		t.Fatal("offline label stolen")
	}
	for _, change := range []func(*ReclaimRequest){
		func(r *ReclaimRequest) { r.Name = "temporary" },
		func(r *ReclaimRequest) { r.NodeID = otherID },
		func(r *ReclaimRequest) { r.Project = "other" },
		func(r *ReclaimRequest) { r.LastSeen-- },
	} {
		stale := req
		change(&stale)
		_, err := db.ReclaimStationName(ctx, stale)
		requireNameError(t, err, "station-registration-changed")
	}
	req.Apply = false
	preview, err := db.ReclaimStationName(ctx, req)
	if err != nil || preview.ReleasedAt != 0 || preview.NameAvailable || preview.DomainReservedUntil != expires.Unix() {
		t.Fatalf("preview: %+v %v", preview, err)
	}
	if err := db.AuthenticateStation(ctx, old); err != nil {
		t.Fatal("preview revoked station")
	}
	req.Apply = true
	got, err := db.ReclaimStationName(ctx, req)
	if err != nil || got.ReleasedAt != now.Unix() || !got.NameAvailable || got.DomainReservedUntil != expires.Unix() {
		t.Fatalf("release: %+v %v", got, err)
	}
	requireNameError(t, db.AuthenticateStation(ctx, old), "invalid-token")
	if _, err := db.RenameSelfEnrolled(ctx, other, req.Name, nameZone); err != nil {
		t.Fatal(err)
	}
	if from, err := db.SelfEnroll(ctx, req.Project, other, req.Name, deskIP, nameZone); err != nil || from != otherID {
		t.Fatal("temporary registration changed", err)
	}
	*now = now.Add(time.Hour)
	check, err := db.ReclaimStationName(ctx, req)
	if err != nil || check.NameAvailable || check.ReleasedAt != got.ReleasedAt {
		t.Fatalf("release replay after reuse: %+v %v", check, err)
	}
	if err := db.AuthenticateStation(ctx, other); err != nil {
		t.Fatal("replay revoked new identity")
	}
	if _, answered, err := db.StationAddresses(ctx, deskDomain); err != nil || answered {
		t.Fatal("old DNS redirected before expiry", err)
	}
	*now = expires
	csr := "updated"
	cert, err := db.StationCertificate(ctx, other, deskIP, StationPolicy{Zone: nameZone}, &csr, testNameIssuer{})
	if err != nil || !slices.Equal(cert.Names, []string{deskDomain, deskIP}) {
		t.Fatalf("reissue: %v %v", cert.Names, err)
	}
}

func TestReclaimRefusesReconnectedAndManualNodes(t *testing.T) {
	ctx := t.Context()
	db, now, old, id := registeredDesk(t)
	req := ReclaimRequest{NodeID: id, Project: "firmware", Name: "desk-one", Zone: nameZone, LastSeen: now.Unix()}
	*now = now.Add(time.Hour)
	if _, err := db.ReclaimStationName(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Sync(ctx, old, "", stationInventory("board", "serial")); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Hour)
	req.Apply = true
	_, err := db.ReclaimStationName(ctx, req)
	requireNameError(t, err, "station-registration-changed")
	manual := enrollStation(t, db, "manual", "personal")
	list, err := db.ProjectNodes(ctx, "firmware")
	if err != nil || len(list) != 2 || list[1].Name != "manual" {
		t.Fatalf("nodes: %v %v", list, err)
	}
	req.NodeID, req.Name, req.LastSeen = list[1].ID, list[1].Name, list[1].LastSeen
	_, err = db.ReclaimStationName(ctx, req)
	requireNameError(t, err, "station-registration-changed")
	for _, token := range []string{old, manual} {
		if err := db.AuthenticateStation(ctx, token); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReclaimProtectsAllocationUntilConfirmedStopped(t *testing.T) {
	ctx := t.Context()
	db, now, old, id := registeredDesk(t)
	req := ReclaimRequest{NodeID: id, Project: "firmware", Name: "desk-one", Zone: nameZone, LastSeen: now.Unix(), Apply: true}
	project, err := db.IssueProjectToken(ctx, req.Project)
	if err != nil {
		t.Fatal(err)
	}
	alloc, err := db.Allocate(ctx, project, AllocationRequest{RequestID: "example-claim", Capabilities: []string{"serial"}})
	if err != nil || alloc.State != "claiming" {
		t.Fatalf("allocation %+v %v", alloc, err)
	}
	if deliveries, err := db.Sync(ctx, old, "", stationInventory("board", "serial")); err != nil || len(deliveries) != 1 {
		t.Fatalf("claim %v %v", deliveries, err)
	}
	*now = now.Add(72 * time.Hour)
	_, err = db.ReclaimStationName(ctx, req)
	requireNameError(t, err, "node-has-unsettled-allocations")
	requireNameError(t, db.Unenroll(ctx, old, id), "node-has-unsettled-allocations")
	if err := db.RevokeNode(ctx, id); err != nil {
		t.Fatal(err)
	}
	_, err = db.ReclaimStationName(ctx, req)
	requireNameError(t, err, "node-has-unsettled-allocations")
	_, err = db.SelfEnroll(ctx, req.Project, credential(), req.Name, deskIP, nameZone)
	requireNameError(t, err, "station-name-in-use")
	if err := db.ResolveRetired(ctx, alloc.ID, "confirmed in fixture", true); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SelfEnroll(ctx, req.Project, credential(), req.Name, deskIP, nameZone); err != nil {
		t.Fatal("settled identity still reserved", err)
	}
}

func TestConcurrentRegistrationAfterReclaim(t *testing.T) {
	ctx := t.Context()
	db, now, _, id := registeredDesk(t)
	req := ReclaimRequest{NodeID: id, Project: "firmware", Name: "desk-one", Zone: nameZone, LastSeen: now.Unix(), Apply: true}
	*now = now.Add(time.Hour)
	if _, err := db.ReclaimStationName(ctx, req); err != nil {
		t.Fatal(err)
	}
	const count = 8
	done := make(chan error, count)
	for range count {
		go func() {
			_, err := db.SelfEnroll(ctx, req.Project, credential(), req.Name, deskIP, nameZone)
			done <- err
		}()
	}
	winners := 0
	for range count {
		if err := <-done; err == nil {
			winners++
		} else {
			requireNameError(t, err, "station-name-in-use")
		}
	}
	if winners != 1 {
		t.Fatalf("expected one registration, got %d", winners)
	}
}
