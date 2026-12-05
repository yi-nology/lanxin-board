package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	return st
}

func TestMigrateIdempotent(t *testing.T) {
	st := newStore(t)
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("second migrate should be a no-op, got %v", err)
	}
}

func TestInsertMessagesDedup(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	now := time.Now()
	msgs := []Message{
		{Key: "k1", ChatID: "c1", ChatName: "甲", Sender: "乙", SendTime: now, Type: "text", Text: "hi", CreatedAt: now},
		{Key: "k2", ChatID: "c1", ChatName: "甲", Sender: "乙", SendTime: now, Type: "text", Text: "yo", CreatedAt: now},
	}
	n, err := st.InsertMessages(ctx, msgs)
	if err != nil || n != 2 {
		t.Fatalf("insert n=%d err=%v", n, err)
	}
	if n, err = st.InsertMessages(ctx, msgs); err != nil || n != 0 {
		t.Fatalf("dedupe n=%d err=%v", n, err)
	}
}

func TestItemLifecycle(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	now := time.Now()
	it := Item{ID: "alert:pipeline:1", Kind: "alert", ChatID: "g1", Title: "t", Snippet: "s",
		Severity: "high", CorrelationKey: "pipeline:1", Count: 1,
		FirstSeen: now, LastSeen: now, State: "new", MsgKeys: []string{"m1"}}
	if err := st.UpsertItem(ctx, it); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetItem(ctx, it.ID)
	if err != nil || got == nil || got.Count != 1 || len(got.MsgKeys) != 1 {
		t.Fatalf("get=%+v err=%v", got, err)
	}
	it.Count = 2
	it.MsgKeys = append(it.MsgKeys, "m2")
	if err := st.UpsertItem(ctx, it); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetItem(ctx, it.ID)
	if got.Count != 2 || len(got.MsgKeys) != 2 {
		t.Fatalf("upsert lost fields: %+v", got)
	}
	ok, err := st.SetItemState(ctx, it.ID, "resolved", "auto:resolved", now)
	if err != nil || !ok {
		t.Fatalf("set state ok=%v err=%v", ok, err)
	}
	items, err := st.ListItems(ctx, "alert", "resolved", 10)
	if err != nil || len(items) != 1 {
		t.Fatalf("list=%d err=%v", len(items), err)
	}
	if missing, _ := st.GetItem(ctx, "nope"); missing != nil {
		t.Fatal("missing item should be nil,nil")
	}
}

func TestMetaAndPrune(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	if err := st.MetaSet(ctx, "cursor", "x"); err != nil {
		t.Fatal(err)
	}
	if v, err := st.MetaGet(ctx, "cursor"); err != nil || v != "x" {
		t.Fatalf("meta=%q err=%v", v, err)
	}
	old := time.Now().AddDate(0, 0, -40)
	msgs := []Message{{Key: "old", ChatID: "c", SendTime: old, Text: "x", CreatedAt: old}}
	if _, err := st.InsertMessages(ctx, msgs); err != nil {
		t.Fatal(err)
	}
	n, err := st.PruneMessages(ctx, time.Now().AddDate(0, 0, -30))
	if err != nil || n != 1 {
		t.Fatalf("prune n=%d err=%v", n, err)
	}
}
