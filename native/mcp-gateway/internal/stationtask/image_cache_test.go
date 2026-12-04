//go:build decklab_registry_slice

package stationtask

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestImageCacheProtectsQueuedSourcesAndReferencedLegacyPlans(t *testing.T) {
	ctx := t.Context()
	db, _ := boardJournalFixture(t)
	image, sha, hold := strings.Repeat("3", 24), strings.Repeat("a", 64), strings.Repeat("b", 64)
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{testArtifactSchema, nil},
		{`CREATE TABLE flash_plans(id TEXT,document TEXT,created REAL)`, nil},
		{`INSERT INTO transfer_artifacts VALUES (?, 'web','','upload','Example.directory',1,1,?,'ready',NULL,1,1)`, []any{image, sha}},
		{`INSERT INTO tasks(id,kind,state) VALUES ('active','image-prepare','queued')`, nil},
		{`INSERT INTO tasks(id,kind,state) VALUES ('held','flash','interrupted'), ('done','flash','completed')`, nil},
		{`INSERT INTO task_targets VALUES ('active','',?)`, []any{imagePrepareTarget + image}},
		{`INSERT INTO flash_details VALUES ('active','{"plan_id":"attached","workspace":"active-workspace"}',1),
			('held','{"workspace":"held-workspace"}',1), ('done','{"workspace":"done-workspace"}',1)`, nil},
		{`INSERT INTO flash_plans VALUES
			('attached','{"source_workspaces":["older-source"]}',0),
			('selection','{"selection_task_id":"active","workspace":"selection-workspace"}',0),
			('held-selection','{"selection_task_id":"held","workspace":"held-selection"}',0),
			('done-selection','{"selection_task_id":"done","workspace":"done-selection"}',0),
			('unused','{"workspace":"expired-workspace"}',0),
			('fresh','{"workspace":"fresh-workspace"}',?)`, []any{desktopJournalTime()}},
		{`INSERT INTO flash_resource_holds(resource,task_id,state,updated) VALUES (?, 'active','active',0)`, []any{imageCacheResource + hold}},
		{`INSERT INTO flash_resource_holds(resource,task_id,state,updated) VALUES ('flash-usb:fixture','held','recovery',0)`, nil},
	} {
		if _, err := db.ExecContext(ctx, statement.query, statement.args...); err != nil {
			t.Fatalf("setup %s: %v", statement.query, err)
		}
	}
	frame := fmt.Sprintf(`{"version":1,"sequence":1,"operation":"image-prepare","action":"cache","actor":"system","cache_digest":%q,"workspace":"expired-workspace"}`+"\n", sha)
	var output bytes.Buffer
	if err := ServeStationRegistry(ctx, strings.NewReader(frame), &output, db); err != nil {
		t.Fatal(err)
	}
	var reply registryReply
	if err := json.Unmarshal(output.Bytes(), &reply); err != nil || reply.Status != 200 || reply.ImagePrepare == nil || reply.ImagePrepare.Cache == nil {
		t.Fatalf("cache wire reply: %s, %v", output.String(), err)
	}
	snapshot := *reply.ImagePrepare.Cache
	slices.Sort(snapshot.Digests)
	slices.Sort(snapshot.Workspaces)
	if snapshot.Blocked || !snapshot.PlanExpired || !snapshot.Referenced || !reflect.DeepEqual(snapshot.Directories, []string{image}) ||
		!reflect.DeepEqual(snapshot.Digests, []string{sha, hold}) ||
		!reflect.DeepEqual(snapshot.Workspaces, []string{"active-workspace", "fresh-workspace", "held-selection",
			"held-workspace", "older-source", "selection-workspace"}) {
		t.Fatalf("wrong protection set: %+v", snapshot)
	}
	for _, path := range []string{"fresh-workspace", "unknown-workspace", ""} {
		if fresh, err := readImageCache(ctx, db, "", path); err != nil || fresh.PlanExpired {
			t.Fatalf("non-expired workspace %q: %+v, %v", path, fresh, err)
		}
	}
	if _, err := db.ExecContext(ctx, `UPDATE flash_resource_holds SET state='recovery'`); err != nil {
		t.Fatal(err)
	}
	if blocked, err := readImageCache(ctx, db, "", "expired-workspace"); err != nil || !blocked.Blocked || blocked.Referenced || !blocked.PlanExpired {
		t.Fatalf("recovery hold: %+v, %v", blocked, err)
	}
}
