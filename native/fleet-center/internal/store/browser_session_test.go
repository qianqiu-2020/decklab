package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestBrowserSessionSurvivesRestartAndExpires(t *testing.T) {
	path := filepath.Join(t.TempDir(), "center.sqlite")
	ctx := context.Background()
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	now := time.Now()
	db.now = func() time.Time { return now }
	token, err := db.IssueProjectToken(ctx, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	session, err := db.CreateBrowserSession(ctx, token, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	db.now = func() time.Time { return now }
	browser := WithBrowserSession(ctx, session)
	if project, err := db.Project(browser, ""); err != nil || project != "fixture" {
		t.Fatalf("reopened browser session: %q, %v", project, err)
	}
	now = now.Add(BrowserSessionLifetime)
	if _, err := db.Project(browser, ""); err == nil {
		t.Fatal("expired browser session still authenticates")
	}
}
