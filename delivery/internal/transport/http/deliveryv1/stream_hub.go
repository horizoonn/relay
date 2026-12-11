package deliveryv1

import (
	"context"
	"errors"
	"sync"
	"uuid"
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

type streamHub struct {
	mu      sync.Mutex
	total   int
	owners  map[uuid.UUID]int
	targets map[streamTarget]map[chan uuid.UUID]context.CancelFunc
}

func (h *streamHub) subscribe(
	target streamTarget,
	cancel context.CancelFunc,
) (<-chan uuid.UUID, func(), error) {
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
		h.targets = make(map[streamTarget]map[chan uuid.UUID]context.CancelFunc)
	}
	if h.targets[target] == nil {
		h.targets[target] = make(map[chan uuid.UUID]context.CancelFunc)
	}
	wake := make(chan uuid.UUID, 1)
	h.targets[target][wake] = cancel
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
		}
	}, nil
}

func (h *streamHub) notify(target streamTarget, id uuid.UUID) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for wake := range h.targets[target] {
		select {
		case <-wake:
		default:
		}
		wake <- id
	}
}

func (h *streamHub) revoke(target streamTarget) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, cancel := range h.targets[target] {
		cancel()
	}
}
