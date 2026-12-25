package imageupdate

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/rcss-labs/stackstead/internal/store"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return NewStore(db)
}

var t0 = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func TestFailedCheckKeepsEarlierResult(t *testing.T) {
	s, ctx := testStore(t), context.Background()
	ok := Check{Ref: "docker.io/library/nginx:1.27", Platform: "linux/amd64", CheckedAt: t0, RemoteDigest: "sha256:new",
		Newer: NewerTags{Minor: "1.28", Truncated: true}, Details: CheckDetails{For: "sha256:new", PlatformDigest: "sha256:plat", Remote: ImageDetails{Version: "2"}}}
	if err := s.SaveCheck(ctx, ok); err != nil {
		t.Fatal(err)
	}
	later := t0.Add(time.Hour)
	if err := s.SaveCheckError(ctx, ok.Ref, ok.Platform, "rate_limited", "slow down", later); err != nil {
		t.Fatal(err)
	}
	got, found, err := s.Check(ctx, ok.Ref, ok.Platform)
	if err != nil || !found {
		t.Fatalf("found %v err %v", found, err)
	}
	want := ok
	want.CheckedAt, want.ErrorKind, want.Error = later, "rate_limited", "slow down"
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
}

func TestPolicyAndSkipSurviveEachOther(t *testing.T) {
	s, ctx := testStore(t), context.Background()
	p, err := s.Policy(ctx, "a", "web")
	if err != nil || p.Policy != PolicyManual {
		t.Fatalf("default policy = %+v, %v", p, err)
	}
	if err := s.SetSkip(ctx, "a", "web", "sha256:x", "1.2"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPolicy(ctx, "a", "web", PolicyNotify); err != nil {
		t.Fatal(err)
	}
	p, _ = s.Policy(ctx, "a", "web")
	if p != (Policy{Policy: PolicyNotify, SkipDigest: "sha256:x", SkipTag: "1.2"}) {
		t.Fatalf("policy = %+v", p)
	}
}

func TestHistoryKeepsNewest50PerStack(t *testing.T) {
	s, ctx := testStore(t), context.Background()
	for i := range 55 {
		if _, err := s.StartRun(ctx, fmt.Sprint("op", i), "a", "update", true, t0.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.StartRun(ctx, "other", "b", "update", true, t0); err != nil {
		t.Fatal(err)
	}
	runs, err := s.History(ctx, "a", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 50 || runs[0].OpID != "op54" || runs[49].OpID != "op5" {
		t.Fatalf("len %d first %s last %s", len(runs), runs[0].OpID, runs[len(runs)-1].OpID)
	}
	if other, _ := s.History(ctx, "b", 100); len(other) != 1 {
		t.Fatalf("stack b history = %d", len(other))
	}
}

func TestMarkInterruptedReportsUnfinishedItems(t *testing.T) {
	s, ctx := testStore(t), context.Background()
	run, _ := s.StartRun(ctx, "op", "a", "update", true, t0)
	done := Item{Service: "db", FromRef: "db:1", ToRef: "db:1", Result: ResultUpdated}
	open := Item{Service: "web", FromRef: "web:1", ToRef: "web:1", Result: ResultUpdating}
	for _, it := range []*Item{&done, &open} {
		if err := s.SaveItem(ctx, run, it); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.MarkInterrupted(ctx, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	runs, _ := s.History(ctx, "a", 10)
	if runs[0].Result != "failed" || runs[0].EndedAt.IsZero() {
		t.Fatalf("run = %+v", runs[0])
	}
	if got := runs[0].Items[0]; got.Result != ResultUpdated {
		t.Errorf("finished item changed to %q", got.Result)
	}
	if got := runs[0].Items[1]; got.Result != ResultRollbackFailed || got.Message == "" {
		t.Errorf("open item = %+v, want rollback_failed with a reason", got)
	}
}

func TestDeleteStackRemovesOnlyThatStack(t *testing.T) {
	s, ctx := testStore(t), context.Background()
	for _, stack := range []string{"a", "b"} {
		if err := s.SetPolicy(ctx, stack, "web", PolicyOff); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveRollback(ctx, Rollback{Stack: stack, Service: "web", ImageID: "sha256:1", Tag: "1", RollbackRef: "r/" + stack, CreatedAt: t0}); err != nil {
			t.Fatal(err)
		}
		run, _ := s.StartRun(ctx, "op"+stack, stack, "update", true, t0)
		if err := s.SaveItem(ctx, run, &Item{Service: "web", Result: ResultUpdated}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteStack(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	rows, _ := s.Rollbacks(ctx)
	if len(rows) != 1 || rows[0].Stack != "b" {
		t.Fatalf("rollbacks = %+v", rows)
	}
	if p, _ := s.Policy(ctx, "a", "web"); p.Policy != PolicyManual {
		t.Errorf("policy of removed stack = %q", p.Policy)
	}
	if h, _ := s.History(ctx, "a", 10); len(h) != 0 {
		t.Errorf("history of removed stack = %d", len(h))
	}
}
