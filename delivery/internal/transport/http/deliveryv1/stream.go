package deliveryv1

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"
	"uuid"

	"github.com/horizoonn/relay/platform/pkg/logger"
	"github.com/horizoonn/relay/shared/pkg/openapi/delivery/v1"

	"github.com/horizoonn/relay/delivery/internal/domain"
	"github.com/horizoonn/relay/delivery/internal/usecase/delivery"
)

const (
	pendingCheckInterval = time.Second
	streamHeartbeat      = 15 * time.Second
	streamWriteTimeout   = 2 * time.Second
)

var (
	errStreamOrigin = errors.New("invalid stream origin")
	errShuttingDown = errors.New("delivery server shutting down")
)

func (s *server) StreamEvents(
	ctx context.Context,
	params deliveryapi.StreamEventsParams,
	w http.ResponseWriter,
) error {
	request, ok := requestFromContext(ctx)
	if !ok {
		return errStreamOrigin
	}
	origins := request.Header.Values("Origin")
	if len(origins) > 1 || (len(origins) == 1 && origins[0] != s.origin) {
		return errStreamOrigin
	}
	select {
	case <-s.shutdown:
		return errShuttingDown
	default:
	}
	access, ok := accessFromContext(ctx)
	if !ok {
		return errUnauthenticated
	}
	ctx, cancel := context.WithDeadline(ctx, access.ExpiresAt)
	defer cancel()

	target := streamTarget{
		owner:  access.UserID,
		client: uuid.UUID(params.ClientID),
	}
	wake, release, err := s.streams.subscribe(target, cancel)
	if err != nil {
		return err
	}
	defer release()

	pending, err := s.pendingSnapshot(ctx, target)
	if !time.Now().Before(access.ExpiresAt) {
		return errUnauthenticated
	}
	if err != nil {
		return err
	}
	select {
	case <-s.shutdown:
		return errShuttingDown
	default:
	}
	controller := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	if !writeFrame(ctx, w, controller, ": connected\n\n") {
		return nil
	}
	if s.openStream != nil {
		closeStream := s.openStream()
		defer closeStream()
	}
	s.watchPending(ctx, w, controller, target, wake, pending)
	return nil
}

func (s *server) watchPending(
	ctx context.Context, w http.ResponseWriter, controller *http.ResponseController,
	target streamTarget, wake *streamSubscription, pending delivery.PendingSnapshot,
) {
	var lastSent uuid.UUID
	send := func(id uuid.UUID, refresh bool) bool {
		if id == uuid.Nil() || (id == lastSent && !refresh) {
			return true
		}
		lastSent = id
		return writeFrame(ctx, w, controller, "event: delivery_pending\ndata: {\"delivery_id\":\""+id.String()+"\"}\n\n")
	}
	if !send(pending.DeliveryID, false) {
		return
	}
	applySnapshot := func(latest delivery.PendingSnapshot) bool {
		if latest == pending {
			return true
		}
		refresh := latest.LastInsertion != pending.LastInsertion && latest.LastInsertion != lastSent
		pending = latest
		return send(latest.DeliveryID, refresh)
	}
	poll := time.NewTicker(pendingCheckInterval)
	defer poll.Stop()
	heartbeat := time.NewTicker(streamHeartbeat)
	defer heartbeat.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.shutdown:
			return
		case id := <-wake.hints:
			if !send(id, false) {
				return
			}
		case update := <-wake.snapshots:
			if !applySnapshot(update) {
				return
			}
		case <-poll.C:
			if !s.streams.isPoller(target, wake) {
				continue
			}
			latest, err := s.pollPending(ctx, target, pending, wake)
			if err != nil || !applySnapshot(latest) {
				return
			}
		case <-heartbeat.C:
			if !writeFrame(ctx, w, controller, ": keepalive\n\n") {
				return
			}
		}
	}
}

func (s *server) pollPending(
	ctx context.Context, target streamTarget, pending delivery.PendingSnapshot,
	wake *streamSubscription,
) (delivery.PendingSnapshot, error) {
	latest, err := s.pendingSnapshot(ctx, target)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Warn("delivery stream pending poll failed", logger.ErrorFields(err)...)
			if errors.Is(err, domain.ErrNotFound) {
				s.streams.revoke(target)
			}
		}
		return pending, err
	}
	if latest != pending {
		s.streams.broadcast(target, latest, wake)
	}
	return latest, nil
}

func (s *server) pendingSnapshot(
	ctx context.Context,
	target streamTarget,
) (delivery.PendingSnapshot, error) {
	check, cancel := context.WithTimeout(ctx, pendingCheckInterval)
	defer cancel()
	return s.service.PendingSnapshot(check, target.owner, target.client)
}

func writeFrame(
	ctx context.Context,
	w http.ResponseWriter,
	controller *http.ResponseController,
	frame string,
) bool {
	if ctx.Err() != nil {
		return false
	}
	deadline := time.Now().Add(streamWriteTimeout)
	if expires, ok := ctx.Deadline(); ok && expires.Before(deadline) {
		deadline = expires
	}
	if err := controller.SetWriteDeadline(deadline); err != nil {
		return false
	}
	if _, err := io.WriteString(w, frame); err != nil {
		return false
	}
	if err := controller.Flush(); err != nil {
		return false
	}
	return controller.SetWriteDeadline(time.Time{}) == nil
}
