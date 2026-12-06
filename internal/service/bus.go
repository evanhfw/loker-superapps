package service

import (
	"encoding/json"
	"sync"
)

// Event is a committed row of the events table.
type Event struct {
	ID      string          `json:"id"`
	At      string          `json:"at"`
	Actor   string          `json:"actor"`
	Type    string          `json:"type"`
	Ref     string          `json:"ref"`
	Payload json.RawMessage `json:"payload"`
	// After is set on bus-only events (empty ID): the events table rowid they follow.
	After int64 `json:"-"`
}

// Change is what one committed command touched.
type Change struct {
	Events       []Event
	Applications bool // applications, their steps, notes or documents
	Watchlist    bool // watch items
	Actions      bool // actions
}

// Bus fans committed events out to subscribers in memory.
type Bus struct {
	mu   sync.Mutex
	subs map[chan Event]struct{}
}

// Subscribe returns a channel of events published from now on, and a func that ends
// the subscription. A subscriber that falls more than buffer events behind has its
// channel closed; it catches up from the events table and subscribes again.
func (b *Bus) Subscribe(buffer int) (<-chan Event, func()) {
	ch := make(chan Event, max(buffer, 1))
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.subs == nil {
		b.subs = map[chan Event]struct{}{}
	}
	b.subs[ch] = struct{}{}
	return ch, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.drop(ch)
	}
}

// Publish never blocks.
func (b *Bus) Publish(e Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs {
		select {
		case ch <- e:
		default:
			b.drop(ch)
		}
	}
}

func (b *Bus) drop(ch chan Event) {
	if _, ok := b.subs[ch]; ok {
		delete(b.subs, ch)
		close(ch)
	}
}
