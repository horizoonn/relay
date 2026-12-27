package deliveryv1

import (
	"context"
	"errors"
	"sync"
	"uuid"

	"github.com/horizoonn/relay/delivery/internal/domain"
)

const (
	maxStreams          = 128
	maxStreamsPerOwner  = 12
	maxStreamsPerClient = 4
)

var errStreamLimit = errors.New("stream limit reached")

type streamTarget struct {
	owner  uuid.UUID
	client uuid.UUID
}

type streamSubscription struct {
	hints     chan uuid.UUID
	snapshots chan domain.PendingSnapshot
}

type streamHub struct {
	mu      sync.Mutex
	total   int
	owners  map[uuid.UUID]int
	targets map[streamTarget]map[*streamSubscription]context.CancelFunc
	pollers map[streamTarget]*streamSubscription
}

func (h *streamHub) subscribe(
	target streamTarget,
	cancel context.CancelFunc,
) (*streamSubscription, func(), error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.total >= maxStreams ||
		h.owners[target.owner] >= maxStreamsPerOwner ||
		len(h.targets[target]) >= maxStreamsPerClient {
		return nil, nil, errStreamLimit
	}
	if h.owners == nil {
		h.owners = make(map[uuid.UUID]int)
	}
	if h.targets == nil {
		h.targets = make(map[streamTarget]map[*streamSubscription]context.CancelFunc)
		h.pollers = make(map[streamTarget]*streamSubscription)
	}
	if h.targets[target] == nil {
		h.targets[target] = make(map[*streamSubscription]context.CancelFunc)
	}
	wake := &streamSubscription{hints: make(chan uuid.UUID, 1), snapshots: make(chan domain.PendingSnapshot, 1)}
	h.targets[target][wake] = cancel
	if h.pollers[target] == nil {
		h.pollers[target] = wake
	}
	h.owners[target.owner]++
	h.total++
	return wake, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if _, exists := h.targets[target][wake]; !exists {
			return
		}
		delete(h.targets[target], wake)
		h.total--
		if h.owners[target.owner] <= 1 {
			delete(h.owners, target.owner)
		} else {
			h.owners[target.owner]--
		}
		if len(h.targets[target]) == 0 {
			delete(h.targets, target)
			delete(h.pollers, target)
		} else if h.pollers[target] == wake {
			for next := range h.targets[target] {
				h.pollers[target] = next
				break
			}
		}
	}, nil
}

func (h *streamHub) isPoller(target streamTarget, wake *streamSubscription) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.pollers[target] == wake
}

func (h *streamHub) notify(target streamTarget, id uuid.UUID) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for wake := range h.targets[target] {
		offerLatest(wake.hints, id)
	}
}

func (h *streamHub) broadcast(target streamTarget, snapshot domain.PendingSnapshot, except *streamSubscription) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for wake := range h.targets[target] {
		if wake != except {
			offerLatest(wake.snapshots, snapshot)
		}
	}
}

func offerLatest[T any](ch chan T, value T) {
	select {
	case <-ch:
	default:
	}
	ch <- value
}

func (h *streamHub) revoke(target streamTarget) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, cancel := range h.targets[target] {
		cancel()
	}
}
