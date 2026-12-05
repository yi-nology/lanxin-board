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

func TestOpenItemsForChatKinds(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	now := time.Now()
	seed := []Item{
		{ID: "pending:c1:new", Kind: "pending", ChatID: "c1", State: StateNew, FirstSeen: now, LastSeen: now},
		{ID: "mention:c1:new", Kind: "mention", ChatID: "c1", State: StateNew, FirstSeen: now, LastSeen: now},
		{ID: "alert:c1:new", Kind: "alert", ChatID: "c1", State: StateNew, FirstSeen: now, LastSeen: now},
		{ID: "pending:c1:done", Kind: "pending", ChatID: "c1", State: StateDone, FirstSeen: now, LastSeen: now},
		{ID: "pending:c2:new", Kind: "pending", ChatID: "c2", State: StateNew, FirstSeen: now, LastSeen: now},
		{ID: "mention:c2:new", Kind: "mention", ChatID: "c2", State: StateNew, FirstSeen: now, LastSeen: now},
	}
	for _, it := range seed {
		if err := st.UpsertItem(ctx, it); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.OpenItemsForChatKinds(ctx, "c1", []string{"pending", "mention"})
	if err != nil {
		t.Fatal(err)
	}
	ids := make(map[string]bool, len(got))
	for _, it := range got {
		ids[it.ID] = true
	}
	if len(got) != 2 || !ids["pending:c1:new"] || !ids["mention:c1:new"] {
		t.Fatalf("got %d rows: %+v", len(got), got)
	}
}

func TestListPendingBefore(t *testing.T) {
	st := newStore(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	cutoff := now.Add(-time.Hour)
	seed := []Item{
		{ID: "pending:old1", Kind: "pending", ChatID: "c1", State: StateNew,
			FirstSeen: now.Add(-4 * time.Hour), LastSeen: now.Add(-3 * time.Hour)},
		{ID: "pending:old2", Kind: "pending", ChatID: "c1", State: StateNew,
			FirstSeen: now.Add(-3 * time.Hour), LastSeen: now.Add(-2 * time.Hour)},
		{ID: "pending:old3", Kind: "pending", ChatID: "c1", State: StateNew,
			FirstSeen: now.Add(-2 * time.Hour), LastSeen: now.Add(-90 * time.Minute)},
		{ID: "pending:fresh", Kind: "pending", ChatID: "c1", State: StateNew,
			FirstSeen: now, LastSeen: now.Add(-30 * time.Minute)},
		{ID: "alert:old", Kind: "alert", ChatID: "c1", State: StateNew,
			FirstSeen: now.Add(-3 * time.Hour), LastSeen: now.Add(-2 * time.Hour)},
		{ID: "pending:done", Kind: "pending", ChatID: "c1", State: StateDone,
			FirstSeen: now.Add(-3 * time.Hour), LastSeen: now.Add(-2 * time.Hour)},
	}
	for _, it := range seed {
		if err := st.UpsertItem(ctx, it); err != nil {
			t.Fatal(err)
		}
	}
	got, err := st.ListPendingBefore(ctx, cutoff, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("limit not honored: %d rows: %+v", len(got), got)
	}
	if got[0].ID != "pending:old1" || got[1].ID != "pending:old2" {
		t.Fatalf("unexpected rows/order: %+v", got)
	}
	all, err := st.ListPendingBefore(ctx, cutoff, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("got %d rows: %+v", len(all), all)
	}
	for _, it := range all {
		if it.Kind != "pending" || it.State != StateNew || !it.LastSeen.Before(cutoff) {
			t.Fatalf("unexpected row: %+v", it)
		}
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
