package audit

import (
	"sync"
	"sync/atomic"
	"time"
)

// DefaultSubscriberBuffer is the default per-subscriber channel capacity in EventBus.
const DefaultSubscriberBuffer = 64

// EventType identifies the kind of real-time SSE event broadcast by EventBus.
type EventType string

const (
	EventEntityCreated    EventType = "entity.created"
	EventEntityUpdated    EventType = "entity.updated"
	EventArtifactAdded    EventType = "artifact.added"
	EventReindexCompleted EventType = "reindex.completed"
	EventValidationError  EventType = "validation.error"
)

// AllEventTypes returns all supported SSE EventType values.
func AllEventTypes() []EventType {
	return []EventType{
		EventEntityCreated,
		EventEntityUpdated,
		EventArtifactAdded,
		EventReindexCompleted,
		EventValidationError,
	}
}

// IsValid reports whether t is a supported EventType.
func (t EventType) IsValid() bool {
	switch t {
	case EventEntityCreated,
		EventEntityUpdated,
		EventArtifactAdded,
		EventReindexCompleted,
		EventValidationError:
		return true
	default:
		return false
	}
}

// Event is a real-time notification broadcast over EventBus to SSE subscribers.
type Event struct {
	ID        int64          `json:"id,omitempty"`
	Type      EventType      `json:"type"`
	Timestamp time.Time      `json:"timestamp"`
	Project   string         `json:"project,omitempty"`
	EntityUID string         `json:"entity_uid,omitempty"`
	Actor     string         `json:"actor,omitempty"`
	RunID     string         `json:"run_id,omitempty"`
	Payload   map[string]any `json:"payload,omitempty"`
}

// EventBus is a non-blocking, thread-safe in-memory pub/sub bus for SSE clients.
// Slow subscribers whose channel buffer fills up have events dropped without blocking publishers.
type EventBus struct {
	defaultBuf int
	seq        atomic.Int64
	dropped    atomic.Uint64

	mu     sync.RWMutex
	closed bool
	nextID uint64
	subs   map[uint64]chan Event
}

// NewEventBus creates an EventBus with the given per-subscriber buffer size.
// If bufferSize <= 0, DefaultSubscriberBuffer is used.
func NewEventBus(bufferSize int) *EventBus {
	if bufferSize <= 0 {
		bufferSize = DefaultSubscriberBuffer
	}
	return &EventBus{
		defaultBuf: bufferSize,
		subs:       make(map[uint64]chan Event),
	}
}

// Subscribe registers a new subscriber using the bus's default buffer size.
// Calling the returned unsubscribe function removes the subscriber and closes its channel.
func (b *EventBus) Subscribe() (<-chan Event, func()) {
	return b.SubscribeWithBuffer(b.defaultBuf)
}

// SubscribeWithBuffer registers a new subscriber with a custom channel buffer size.
// If bufferSize <= 0, the bus's default buffer size is used.
func (b *EventBus) SubscribeWithBuffer(bufferSize int) (<-chan Event, func()) {
	if bufferSize <= 0 {
		bufferSize = b.defaultBuf
	}

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		ch := make(chan Event)
		close(ch)
		return ch, func() {}
	}

	b.nextID++
	id := b.nextID
	ch := make(chan Event, bufferSize)
	b.subs[id] = ch
	b.mu.Unlock()

	var once sync.Once
	unsubscribe := func() {
		once.Do(func() {
			b.mu.Lock()
			if existing, ok := b.subs[id]; ok {
				delete(b.subs, id)
				close(existing)
			}
			b.mu.Unlock()
		})
	}

	return ch, unsubscribe
}

// Publish broadcasts ev to all active subscribers without blocking.
// If a subscriber's buffer is full, the event is dropped for that subscriber
// while remaining subscribers continue receiving events normally.
func (b *EventBus) Publish(ev Event) {
	if ev.ID == 0 {
		ev.ID = b.seq.Add(1)
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	} else {
		ev.Timestamp = ev.Timestamp.UTC()
	}

	b.mu.RLock()
	defer b.mu.RUnlock()

	if b.closed {
		return
	}

	for _, ch := range b.subs {
		select {
		case ch <- ev:
		default:
			b.dropped.Add(1)
		}
	}
}

// SubscriberCount returns the number of currently active subscribers.
func (b *EventBus) SubscriberCount() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.subs)
}

// DroppedCount returns the total number of events dropped across slow subscribers.
func (b *EventBus) DroppedCount() uint64 {
	return b.dropped.Load()
}

// Close closes the bus and all active subscriber channels.
// Subsequent Publish calls become no-ops and Subscribe returns a closed channel.
func (b *EventBus) Close() {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.closed {
		return
	}
	b.closed = true
	for id, ch := range b.subs {
		delete(b.subs, id)
		close(ch)
	}
}
