package audit

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	auditchain "github.com/oekit/pkg/auditchain"
)

func newLog(t *testing.T) (*Log, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "audit.jsonl")
	l, err := New(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l, p
}

func nowTs() string { return time.Now().Format(time.RFC3339Nano) }

func readEvents(t *testing.T, p string) []Event {
	t.Helper()
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var out []Event
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		if line == "" {
			continue
		}
		var ev Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("unmarshal %q: %v", line, err)
		}
		out = append(out, ev)
	}
	return out
}

func TestAppendAndVerify(t *testing.T) {
	l, _ := newLog(t)
	for i := 0; i < 3; i++ {
		if err := l.Append(Event{Ts: nowTs(), Actor: "user", Action: "reply",
			ChatID: "c1", ChatName: "甲", TextHash: HashText("hi"), Origin: "ui",
			Result: "ok", MsgID: "m1"}); err != nil {
			t.Fatal(err)
		}
	}
	res, err := l.Verify()
	if err != nil || !res.OK || res.Checked != 3 {
		t.Fatalf("verify=%+v err=%v", res, err)
	}
}

func TestVerifyDetectsTamper(t *testing.T) {
	l, p := newLog(t)
	_ = l.Append(Event{Action: "reply", ChatID: "c1", Result: "ok", Ts: nowTs()})
	_ = l.Append(Event{Action: "reply", ChatID: "c2", Result: "ok", Ts: nowTs()})
	raw, _ := os.ReadFile(p)
	tampered := strings.Replace(string(raw), `"chat_id":"c1"`, `"chat_id":"cX"`, 1)
	if err := os.WriteFile(p, []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}
	l2, err := New(p)
	if err != nil {
		t.Fatal(err)
	}
	defer l2.Close()
	res, err := l2.Verify()
	if err != nil {
		t.Fatal(err)
	}
	if res.OK {
		t.Fatal("tampered chain passed verification")
	}
	if res.FirstBrokenID != "1" {
		t.Fatalf("first broken id=%q, want 1", res.FirstBrokenID)
	}
}

func TestAppendContinuesAfterRestart(t *testing.T) {
	l, p := newLog(t)
	_ = l.Append(Event{Action: "reply", ChatID: "c1", Result: "ok", Ts: nowTs()})
	l2, err := New(p)
	if err != nil {
		t.Fatal(err)
	}
	defer l2.Close()
	if err := l2.Append(Event{Action: "reply", ChatID: "c2", Result: "ok", Ts: nowTs()}); err != nil {
		t.Fatal(err)
	}
	res, _ := l2.Verify()
	if !res.OK || res.Checked != 2 {
		t.Fatalf("res=%+v", res)
	}
	evs := readEvents(t, p)
	if len(evs) != 2 || evs[0].PrevHash != auditchain.GenesisHash || evs[1].PrevHash != evs[0].Hash {
		t.Fatalf("chain not resumed: %+v", evs)
	}
}

func TestAppendDefaultsEmptyTs(t *testing.T) {
	l, p := newLog(t)
	before := time.Now().Add(-time.Second)
	if err := l.Append(Event{Action: "reply", ChatID: "c1", Result: "ok"}); err != nil {
		t.Fatal(err)
	}
	evs := readEvents(t, p)
	got, err := time.Parse(time.RFC3339Nano, evs[0].Ts)
	if err != nil {
		t.Fatalf("stored ts %q not RFC3339Nano: %v", evs[0].Ts, err)
	}
	if got.Before(before) || got.After(time.Now().Add(time.Second)) {
		t.Fatalf("stored ts %v not ≈ now", got)
	}
	if got.Location() != time.UTC || got.Nanosecond()%1000 != 0 {
		t.Fatalf("stored ts %v not UTC/microsecond normalized", got)
	}
	if res, err := l.Verify(); err != nil || !res.OK || res.Checked != 1 {
		t.Fatalf("verify=%+v err=%v", res, err)
	}
}

func TestAppendNormalizesTs(t *testing.T) {
	l, p := newLog(t)
	if err := l.Append(Event{Ts: "2026-01-02T03:04:05.123456789+08:00", Action: "reply"}); err != nil {
		t.Fatal(err)
	}
	if got, want := readEvents(t, p)[0].Ts, "2026-01-01T19:04:05.123456Z"; got != want {
		t.Fatalf("ts=%q want %q", got, want)
	}
}

func TestAppendRejectsUnparseableTs(t *testing.T) {
	l, p := newLog(t)
	if err := l.Append(Event{Ts: "昨天下午", Action: "reply"}); err == nil {
		t.Fatal("unparseable ts accepted")
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 0 {
		t.Fatalf("failed append wrote %q", raw)
	}
	res, err := l.Verify()
	if err != nil || !res.OK || res.Checked != 0 {
		t.Fatalf("verify=%+v err=%v", res, err)
	}
}

func TestAppendConcurrent(t *testing.T) {
	l, p := newLog(t)
	const writers, perWriter = 8, 10
	var wg sync.WaitGroup
	errCh := make(chan error, writers)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < perWriter; j++ {
				if err := l.Append(Event{Actor: "user", Action: "reply",
					ChatID: fmt.Sprintf("c%d", i), Result: "ok"}); err != nil {
					errCh <- err
					return
				}
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	res, err := l.Verify()
	if err != nil || !res.OK || res.Checked != writers*perWriter {
		t.Fatalf("verify=%+v err=%v", res, err)
	}
	for i, ev := range readEvents(t, p) {
		if ev.ID != uint64(i+1) {
			t.Fatalf("event %d has id %d", i, ev.ID)
		}
	}
}

func TestNewRejectsMalformedLine(t *testing.T) {
	l, p := newLog(t)
	if err := l.Append(Event{Action: "reply", ChatID: "c1", Result: "ok"}); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("{not-json}\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = New(p)
	if err == nil {
		t.Fatal("malformed line accepted")
	}
	if !strings.Contains(err.Error(), "第 2 行") {
		t.Fatalf("error does not name line 2: %v", err)
	}
}

func TestNewRejectsNonAuditJSONLine(t *testing.T) {
	p := filepath.Join(t.TempDir(), "audit.jsonl")
	if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := New(p)
	if err == nil {
		t.Fatal("valid JSON without chain fields accepted")
	}
	if !strings.Contains(err.Error(), "第 1 行") {
		t.Fatalf("error does not name line 1: %v", err)
	}
}

// TestNewRejectsMissingFinalNewline：非空文件末行缺换行时，O_APPEND 会把下一条
// 事件拼到残缺行尾使整链不可读；必须显式拒绝并指出路径。
func TestNewRejectsMissingFinalNewline(t *testing.T) {
	p := filepath.Join(t.TempDir(), "audit.jsonl")
	if err := os.WriteFile(p, []byte(`{"id":1,"action":"reply"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := New(p)
	if err == nil {
		t.Fatal("末行缺换行必须拒绝")
	}
	if !strings.Contains(err.Error(), p) {
		t.Fatalf("错误未指明路径 %q: %v", p, err)
	}
	if !strings.Contains(err.Error(), "换行") {
		t.Fatalf("错误未说明可操作原因: %v", err)
	}
}

func TestVerifyEmptyLog(t *testing.T) {
	l, _ := newLog(t)
	res, err := l.Verify()
	if err != nil || !res.OK || res.Checked != 0 {
		t.Fatalf("verify=%+v err=%v", res, err)
	}
}

func TestFileMode0600(t *testing.T) {
	_, p := newLog(t)
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("mode=%o want 600", perm)
	}
}

func TestHashText(t *testing.T) {
	a, b := HashText("hi"), HashText("hi")
	if a != b {
		t.Fatal("HashText not deterministic")
	}
	if len(a) != 16 || strings.Trim(a, "0123456789abcdef") != "" {
		t.Fatalf("HashText=%q not 16 lowercase hex chars", a)
	}
	if a == HashText("hi ") {
		t.Fatal("HashText collision on different input")
	}
	if got, want := a, "8f434346648f6b96"; got != want {
		t.Fatalf("HashText(hi)=%q want %q", got, want)
	}
}
