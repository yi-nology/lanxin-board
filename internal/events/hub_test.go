package events

import (
	"testing"
	"time"

	pkgsse "github.com/oekit/pkg/sse"
)

// 编译期对齐 pkg/sse 契约：Hub 必须可作 Source，Replay 必须匹配 ReplayFunc。
var (
	_ pkgsse.Source     = (*Hub)(nil)
	_ pkgsse.ReplayFunc = New().Replay
)

func TestEmitSubscribeReplay(t *testing.T) {
	h := New()
	ch, cancel := h.Subscribe()
	defer cancel()

	h.Emit("state", `{"a":1}`)
	h.Emit("state", `{"a":2}`)

	first := <-ch
	second := <-ch
	if first.ID != 1 || second.ID != 2 || second.Data != `{"a":2}` {
		t.Fatalf("events: %+v %+v", first, second)
	}

	replay := h.Replay(1)
	if len(replay) != 1 || replay[0].ID != 2 {
		t.Fatalf("replay=%+v", replay)
	}
}

func TestSlowSubscriberDropped(t *testing.T) {
	h := New()
	ch, _ := h.Subscribe()
	// 缓冲 64 + 一次溢出 → 订阅被断开，channel 关闭
	for i := 0; i < 65; i++ {
		h.Emit("state", "x")
	}
	deadline := time.After(2 * time.Second)
	closed := false
	for !closed {
		select {
		case _, ok := <-ch:
			if !ok {
				closed = true
			}
		case <-deadline:
			t.Fatal("slow subscriber channel not closed")
		}
	}
}

func TestRingBounded(t *testing.T) {
	h := New()
	for i := 0; i < 300; i++ {
		h.Emit("state", "x")
	}
	if got := len(h.Replay(0)); got != 256 {
		t.Fatalf("ring size=%d", got)
	}
}

func TestCloseIsTerminal(t *testing.T) {
	h := New()
	ch, cancel := h.Subscribe()

	h.Close()

	// Close 关闭既有订阅
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("subscriber channel not closed by Close")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not close subscriber channel")
	}
	cancel() // Close 之后取消必须是 no-op（不得重复 close）

	// Close 后 Emit 是 no-op：不分配 ID、不进回放窗口
	h.Emit("state", "x")
	if got := h.Replay(0); len(got) != 0 {
		t.Fatalf("emit after Close kept events: %+v", got)
	}

	// Close 后 Subscribe 返回已关闭通道与 no-op 取消
	ch2, cancel2 := h.Subscribe()
	if _, ok := <-ch2; ok {
		t.Fatal("Subscribe after Close returned an open channel")
	}
	cancel2()
	cancel2()

	h.Close() // 幂等
}
