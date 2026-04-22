// Package realtime provides an in-memory, goroutine-safe pub/sub hub used to
// fan out chat messages to every subscribed WebSocket client of a project.
//
// The hub is intentionally decoupled from the WebSocket library: it only
// speaks in domain.MessageView values so it can be reused (or replaced with a
// Redis-backed implementation later) without touching the handler layer.
//
// Scope: single-instance only. Horizontal scaling will need a broker in front
// (e.g. Redis pub/sub) so every replica sees every publish.
package realtime

import (
	"sync"

	"github.com/Deta0ne/project-go-be/internal/domain"
)

// subscriberBufferSize is the per-subscriber channel capacity. Large enough
// to ride out short network stalls on the consumer side; small enough that a
// stuck consumer is detected quickly (messages get dropped rather than
// buffering unbounded memory).
const subscriberBufferSize = 32

// subscriber is the internal handle held per active WebSocket connection.
// Using a struct (rather than a bare channel) gives us pointer identity so
// Unsubscribe can remove the exact entry from the per-project set even when
// two channels happen to have the same capacity/type.
type subscriber struct {
	ch chan domain.MessageView
}

// Hub fans messages out from producers (the chat service) to zero or more
// consumers (WebSocket handlers) interested in a particular project room.
type Hub struct {
	mu   sync.RWMutex
	subs map[string]map[*subscriber]struct{}
}

func NewHub() *Hub {
	return &Hub{subs: make(map[string]map[*subscriber]struct{})}
}

// Subscribe registers a new subscriber for the given project room and
// returns the receive channel plus a cancel function. Callers MUST invoke
// cancel (typically via defer) when they are done — otherwise the hub will
// keep referencing the subscriber forever and leak the goroutine that owns
// the channel drain loop.
func (h *Hub) Subscribe(projectID string) (<-chan domain.MessageView, func()) {
	sub := &subscriber{ch: make(chan domain.MessageView, subscriberBufferSize)}

	h.mu.Lock()
	bucket, ok := h.subs[projectID]
	if !ok {
		bucket = make(map[*subscriber]struct{})
		h.subs[projectID] = bucket
	}
	bucket[sub] = struct{}{}
	h.mu.Unlock()

	cancel := func() {
		h.mu.Lock()
		if bucket, ok := h.subs[projectID]; ok {
			if _, present := bucket[sub]; present {
				delete(bucket, sub)
				close(sub.ch)
				if len(bucket) == 0 {
					delete(h.subs, projectID)
				}
			}
		}
		h.mu.Unlock()
	}

	return sub.ch, cancel
}

// Publish delivers msg to every current subscriber of the project room.
// Delivery is non-blocking: if a subscriber's buffer is full the message is
// dropped for that subscriber. This trades at-most-once delivery for
// isolation — one slow WebSocket client can never stall the publisher
// (which runs on the request-serving goroutine of the message sender).
func (h *Hub) Publish(projectID string, msg domain.MessageView) {
	h.mu.RLock()
	defer h.mu.RUnlock()

	bucket, ok := h.subs[projectID]
	if !ok {
		return
	}
	for sub := range bucket {
		select {
		case sub.ch <- msg:
		default:
		}
	}
}
