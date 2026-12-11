package deliveryv1

import (
	"context"
	"errors"
	"testing"
	"uuid"
)

func TestStreamHubCoalescesForTargetAndReleasesQuota(t *testing.T) {
	var hub streamHub
	target := streamTarget{
		owner:  uuid.New(),
		client: uuid.New(),
	}
	foreign := streamTarget{
		owner:  uuid.New(),
		client: target.client,
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	updates, unsubscribe, err := hub.subscribe(target, cancel)
	if err != nil {
		t.Fatal(err)
	}
	for range maxStreamsPerClient - 1 {
		_, release, subscribeErr := hub.subscribe(target, func() {})
		if subscribeErr != nil {
			t.Fatal(subscribeErr)
		}
		defer release()
	}
	if _, _, quotaErr := hub.subscribe(target, func() {}); !errors.Is(quotaErr, errStreamLimit) {
		t.Fatalf("subscribe above quota = %v", quotaErr)
	}
	otherUpdates, releaseOther, err := hub.subscribe(foreign, func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer releaseOther()

	latest := uuid.New()
	hub.notify(target, uuid.New())
	hub.notify(target, latest)
	select {
	case id := <-updates:
		if id != latest {
			t.Fatalf("wake = %v, want %v", id, latest)
		}
	default:
		t.Fatal("missing wake")
	}
	select {
	case <-otherUpdates:
		t.Fatal("wake reached a different owner")
	default:
	}
	hub.revoke(target)
	if ctx.Err() == nil {
		t.Fatal("revoked stream still active")
	}
	unsubscribe()
	_, release, err := hub.subscribe(target, func() {})
	if err != nil {
		t.Fatalf("stream quota was not released: %v", err)
	}
	release()
}

func TestStreamHubEnforcesPerOwnerQuota(t *testing.T) {
	var hub streamHub
	owner := uuid.New()
	otherOwner := uuid.New()

	var releases []func()
	defer func() {
		for _, release := range releases {
			release()
		}
	}()

	for range maxStreamsPerOwner {
		target := streamTarget{
			owner:  owner,
			client: uuid.New(),
		}
		_, release, err := hub.subscribe(target, func() {})
		if err != nil {
			t.Fatalf("subscribe within owner quota: %v", err)
		}
		releases = append(releases, release)
	}

	if _, _, err := hub.subscribe(streamTarget{
		owner:  owner,
		client: uuid.New(),
	}, func() {}); !errors.Is(err, errStreamLimit) {
		t.Fatalf("subscribe above owner quota = %v, want %v", err, errStreamLimit)
	}

	_, otherRelease, err := hub.subscribe(streamTarget{
		owner:  otherOwner,
		client: uuid.New(),
	}, func() {})
	if err != nil {
		t.Fatalf("other owner blocked by first owner quota: %v", err)
	}
	otherRelease()

	releases[0]()
	releases[0]()
	releases = releases[1:]

	_, extraRelease, err := hub.subscribe(streamTarget{
		owner:  owner,
		client: uuid.New(),
	}, func() {})
	if err != nil {
		t.Fatalf("owner quota not freed after release: %v", err)
	}
	extraRelease()
}
