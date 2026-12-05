// Package events 进程内 SSE 广播枢纽：实现 pkg/sse.Source 的频道订阅，
// 并维护 256 帧环形回放窗口（断线重连按 Last-Event-ID 补窗）。
package events

import (
	"sync"

	pkgsse "github.com/oekit/pkg/sse"
)

const ringSize = 256
const subBuffer = 64

type Hub struct {
	mu      sync.Mutex
	nextID  uint64
	ring    []pkgsse.Event
	subs    map[int]chan pkgsse.Event
	nextSub int
	closed  bool
}

func New() *Hub {
	return &Hub{subs: map[int]chan pkgsse.Event{}}
}

func (h *Hub) Subscribe() (<-chan pkgsse.Event, func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	id := h.nextSub
	h.nextSub++
	ch := make(chan pkgsse.Event, subBuffer)
	if h.closed {
		close(ch)
		return ch, func() {}
	}
	h.subs[id] = ch
	return ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if c, ok := h.subs[id]; ok {
			delete(h.subs, id)
			close(c)
		}
	}
}

// Emit 分配单调递增 ID 并广播；慢消费者（缓冲满）被断流，
// 由客户端带 Last-Event-ID 重连 + Replay 补窗（pkg/sse 约定）。
func (h *Hub) Emit(eventType, data string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.nextID++
	ev := pkgsse.Event{ID: h.nextID, Type: eventType, Data: data}
	h.ring = append(h.ring, ev)
	if len(h.ring) > ringSize {
		h.ring = h.ring[len(h.ring)-ringSize:]
	}
	for id, ch := range h.subs {
		select {
		case ch <- ev:
		default:
			delete(h.subs, id)
			close(ch)
		}
	}
}

// Replay 返回 ID > after 的窗口事件（升序）。
func (h *Hub) Replay(after uint64) []pkgsse.Event {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []pkgsse.Event
	for _, ev := range h.ring {
		if ev.ID > after {
			out = append(out, ev)
		}
	}
	return out
}

func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.closed = true
	for id, ch := range h.subs {
		delete(h.subs, id)
		close(ch)
	}
}
