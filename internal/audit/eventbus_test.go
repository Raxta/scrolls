package audit

import (
	"sync"
	"testing"
	"time"
)

func TestEventBus_BroadcastAllEventTypes(t *testing.T) {
	bus := NewEventBus(16)
	defer bus.Close()

	ch1, unsub1 := bus.Subscribe()
	defer unsub1()
	ch2, unsub2 := bus.Subscribe()
	defer unsub2()

	if got := bus.SubscriberCount(); got != 2 {
		t.Fatalf("expected 2 subscribers, got %d", got)
	}

	types := AllEventTypes()
	if len(types) != 5 {
		t.Fatalf("expected 5 event types, got %d", len(types))
	}

	for _, typ := range types {
		if !typ.IsValid() {
			t.Fatalf("expected %q to be valid", typ)
		}
		bus.Publish(Event{
			Type:      typ,
			Project:   "scrolls",
			EntityUID: "scrolls:ticket:SCROLLS-007",
			Actor:     "agent-1",
			RunID:     "run_1",
			Payload:   map[string]any{"kind": string(typ)},
		})
	}

	for subIdx, ch := range []<-chan Event{ch1, ch2} {
		for i, wantType := range types {
			select {
			case ev := <-ch:
				if ev.Type != wantType {
					t.Fatalf("sub[%d] event[%d]: expected type %q, got %q", subIdx, i, wantType, ev.Type)
				}
				if ev.ID != int64(i+1) {
					t.Fatalf("sub[%d] event[%d]: expected id=%d, got %d", subIdx, i, i+1, ev.ID)
				}
				if ev.Timestamp.IsZero() {
					t.Fatalf("sub[%d] event[%d]: expected non-zero timestamp", subIdx, i)
				}
			case <-time.After(time.Second):
				t.Fatalf("sub[%d] timed out waiting for event %q", subIdx, wantType)
			}
		}
	}

	if got := bus.DroppedCount(); got != 0 {
		t.Fatalf("expected 0 dropped events, got %d", got)
	}
}

func TestEventBus_SlowSubscriberDoesNotBlockPublisherOrFastSubscribers(t *testing.T) {
	bus := NewEventBus(2)
	defer bus.Close()

	// Slow subscriber never reads from its tiny buffer (capacity 2).
	slowCh, unsubSlow := bus.SubscribeWithBuffer(2)
	defer unsubSlow()

	// Fast subscriber has enough buffer to receive all 50 events.
	const totalEvents = 50
	fastCh, unsubFast := bus.SubscribeWithBuffer(totalEvents)
	defer unsubFast()

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < totalEvents; i++ {
			bus.Publish(Event{
				Type:      EventEntityUpdated,
				Project:   "scrolls",
				EntityUID: "scrolls:ticket:SCROLLS-007",
				Payload:   map[string]any{"seq": i},
			})
		}
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatalf("Publish blocked on slow subscriber")
	}

	// Fast subscriber must receive all events without loss.
	for i := 0; i < totalEvents; i++ {
		select {
		case ev := <-fastCh:
			if ev.Payload["seq"] != i {
				t.Fatalf("fastCh[%d]: expected seq=%d, got %v", i, i, ev.Payload["seq"])
			}
		case <-time.After(time.Second):
			t.Fatalf("fastCh timed out at event %d", i)
		}
	}

	// Slow subscriber only retained its first 2 buffered events; the remaining 48 were dropped.
	if got := len(slowCh); got != 2 {
		t.Fatalf("expected slowCh len=2, got %d", got)
	}
	if got := bus.DroppedCount(); got != totalEvents-2 {
		t.Fatalf("expected DroppedCount=%d, got %d", totalEvents-2, got)
	}
}

func TestEventBus_UnsubscribeAndClose(t *testing.T) {
	bus := NewEventBus(4)

	ch1, unsub1 := bus.Subscribe()
	ch2, _ := bus.Subscribe()

	unsub1()
	unsub1() // idempotent

	if _, open := <-ch1; open {
		t.Fatalf("expected ch1 to be closed after unsubscribe")
	}
	if got := bus.SubscriberCount(); got != 1 {
		t.Fatalf("expected 1 subscriber remaining, got %d", got)
	}

	bus.Close()
	bus.Close() // idempotent

	if _, open := <-ch2; open {
		t.Fatalf("expected ch2 to be closed after bus.Close()")
	}
	if got := bus.SubscriberCount(); got != 0 {
		t.Fatalf("expected 0 subscribers after Close, got %d", got)
	}

	// Publishing after Close must be a safe no-op.
	bus.Publish(Event{Type: EventReindexCompleted})

	// Subscribing after Close must return an already-closed channel.
	ch3, unsub3 := bus.Subscribe()
	defer unsub3()
	if _, open := <-ch3; open {
		t.Fatalf("expected ch3 to be closed when subscribing to a closed bus")
	}
}

func TestEventBus_ConcurrentPublishSubscribeUnsubscribe(t *testing.T) {
	bus := NewEventBus(8)
	defer bus.Close()

	var wg sync.WaitGroup

	// Concurrent publishers
	for p := 0; p < 4; p++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				bus.Publish(Event{
					Type:      EventArtifactAdded,
					Project:   "scrolls",
					EntityUID: "scrolls:ticket:SCROLLS-007",
				})
			}
		}()
	}

	// Concurrent subscribers joining, draining briefly, and unsubscribing
	for s := 0; s < 8; s++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ch, unsub := bus.Subscribe()
			for i := 0; i < 20; i++ {
				select {
				case <-ch:
				default:
				}
			}
			unsub()
		}()
	}

	wg.Wait()
}
