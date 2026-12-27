package email_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"github.com/horizoonn/relay/identity/internal/domain"
	"github.com/horizoonn/relay/identity/internal/secret"
	"github.com/horizoonn/relay/identity/internal/usecase/email"
)

type directMailTransaction struct{}

func (directMailTransaction) WithinTransaction(
	ctx context.Context,
	fn func(context.Context) error,
) error {
	return fn(ctx)
}

type sendError struct{ permanent bool }

func (e *sendError) Error() string   { return "delivery failed" }
func (e *sendError) Permanent() bool { return e.permanent }

type fakeMailQueue struct {
	job         email.MailJob
	claimErr    error
	prepareErr  error
	deleteErr   error
	retryErr    error
	claimedAt   []time.Time
	prepared    []domain.User
	deleted     []email.MailJob
	retriedJobs []email.MailJob
	retriedAt   []time.Time
}

func (q *fakeMailQueue) ClaimEmailJob(_ context.Context, now time.Time) (email.MailJob, error) {
	q.claimedAt = append(q.claimedAt, now)
	if q.claimErr != nil {
		return email.MailJob{}, q.claimErr
	}
	return q.job, nil
}

func (q *fakeMailQueue) MarkEmailJobPrepared(
	_ context.Context,
	_ email.MailJob,
	user domain.User,
) error {
	q.prepared = append(q.prepared, user)
	return q.prepareErr
}

func (q *fakeMailQueue) DeleteEmailJob(_ context.Context, job email.MailJob) error {
	q.deleted = append(q.deleted, job)
	return q.deleteErr
}

func (q *fakeMailQueue) RetryEmailJob(_ context.Context, job email.MailJob, next time.Time) error {
	q.retriedJobs = append(q.retriedJobs, job)
	q.retriedAt = append(q.retriedAt, next)
	return q.retryErr
}

type fakeDeliveryUsers struct {
	user                     domain.User
	err                      error
	getByEmailCalls          int
	getForUpdateByEmailCalls int
}

func (u *fakeDeliveryUsers) GetUserByEmail(_ context.Context, _ string) (domain.User, error) {
	u.getByEmailCalls++
	return u.user, u.err
}

func (u *fakeDeliveryUsers) GetUserForUpdateByEmail(
	_ context.Context,
	_ string,
) (domain.User, error) {
	u.getForUpdateByEmailCalls++
	return u.user, u.err
}

func (u *fakeDeliveryUsers) GetPasswordUpdatedAt(_ context.Context, _ uuid.UUID) (time.Time, error) {
	return u.user.UpdatedAt, u.err
}

type fakeDeliveryTokens struct {
	created   []domain.AccountToken
	createErr error
	token     domain.AccountToken
	getErr    error
}

func (d *fakeDeliveryTokens) CreateAccountToken(_ context.Context, token domain.AccountToken) error {
	d.created = append(d.created, token)
	return d.createErr
}

func (d *fakeDeliveryTokens) GetAccountToken(
	_ context.Context,
	_ [32]byte,
) (domain.AccountToken, error) {
	return d.token, d.getErr
}

type fakeSender struct {
	err    error
	sent   []email.Mail
	onSend func(context.Context, email.Mail)
}

func (s *fakeSender) Send(ctx context.Context, mail email.Mail) error {
	s.sent = append(s.sent, mail)
	if s.onSend != nil {
		s.onSend(ctx, mail)
	}
	return s.err
}

type deliveryFixture struct {
	delivery *email.Delivery
	cipher   *email.Cipher
	queue    *fakeMailQueue
	users    *fakeDeliveryUsers
	tokens   *fakeDeliveryTokens
	sender   *fakeSender
	user     domain.User
	job      email.MailJob
}

func newNoticeDelivery(t *testing.T) deliveryFixture {
	t.Helper()
	now := time.Now().UTC()
	user, err := domain.NewUser("user@example.com", now)
	if err != nil {
		t.Fatal(err)
	}
	cipher, err := email.NewCipher([]byte("unit-delivery-encryption-key-at-least-32-bytes"))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := json.Marshal(map[string]string{"Email": user.Email, "Purpose": "password_changed"})
	if err != nil {
		t.Fatal(err)
	}
	encrypted, err := cipher.Seal(plain)
	if err != nil {
		t.Fatal(err)
	}
	job := email.MailJob{
		ID:               uuid.NewV7(),
		EncryptedPayload: encrypted,
		CreatedAt:        now,
		ExpiresAt:        now.Add(time.Hour),
		LeaseToken:       uuid.NewV7(),
		Attempts:         1,
	}
	f := deliveryFixture{
		cipher: cipher,
		queue:  &fakeMailQueue{job: job},
		users:  &fakeDeliveryUsers{user: user},
		tokens: &fakeDeliveryTokens{},
		sender: &fakeSender{},
		user:   user,
		job:    job,
	}
	f.delivery, err = email.NewDelivery(
		f.queue,
		f.users,
		f.tokens,
		directMailTransaction{},
		cipher,
		f.sender,
		"https://relay.example",
	)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f deliveryFixture) assertNoticeSent(t *testing.T) {
	t.Helper()
	if f.users.getByEmailCalls != 1 {
		t.Fatalf("getByEmailCalls = %d, want 1", f.users.getByEmailCalls)
	}
	if len(f.sender.sent) != 1 {
		t.Fatalf("sent count = %d, want 1", len(f.sender.sent))
	}
	mail := f.sender.sent[0]
	if mail.ID != f.job.ID {
		t.Fatalf("mail.ID = %s, want %s", mail.ID, f.job.ID)
	}
	if !mail.CreatedAt.Equal(f.job.CreatedAt) {
		t.Fatalf("mail.CreatedAt = %v, want %v", mail.CreatedAt, f.job.CreatedAt)
	}
	if mail.To != f.user.Email {
		t.Fatalf("mail.To = %q, want %q", mail.To, f.user.Email)
	}
	if mail.Subject != "Your Relay password was changed" {
		t.Fatalf("mail.Subject = %q, want %q", mail.Subject, "Your Relay password was changed")
	}
	if !strings.Contains(mail.Body, "All existing sessions were revoked") {
		t.Fatalf("mail.Body = %q, want notice text", mail.Body)
	}
	if strings.Contains(mail.Body, "#token=") {
		t.Fatalf("mail.Body unexpectedly contains token fragment: %q", mail.Body)
	}
}

func TestDeliverOne(t *testing.T) {
	t.Parallel()
	temporary := &sendError{}
	permanent := &sendError{permanent: true}
	tests := []struct {
		name       string
		sendErr    error
		badPayload bool
		retryAfter time.Duration
		attempts   int
	}{
		{name: "success"},
		{name: "permanent recipient rejection", sendErr: permanent},
		{name: "temporary SMTP failure", sendErr: temporary, retryAfter: time.Second},
		{name: "wrapped permanent SMTP failure", sendErr: fmt.Errorf("SMTP DATA: %w", permanent)},
		{name: "wrapped temporary SMTP failure", sendErr: fmt.Errorf("SMTP connect: %w", temporary), retryAfter: time.Second},
		{name: "unclassified failure", sendErr: errors.New("delivery interrupted"), retryAfter: time.Second},
		{name: "corrupt payload", badPayload: true},
		{name: "second attempt backs off", sendErr: temporary, attempts: 2, retryAfter: 2 * time.Second},
		{name: "backoff is capped", sendErr: temporary, attempts: 24, retryAfter: 256 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newNoticeDelivery(t)
				if tt.attempts != 0 {
					f.job.Attempts = tt.attempts
				}
				if tt.badPayload {
					f.job.EncryptedPayload = []byte("invalid ciphertext")
				}
				f.queue.job = f.job
				f.sender.err = tt.sendErr
				now := time.Now().UTC()
				worked, err := f.delivery.DeliverOne(t.Context())
				if !worked {
					t.Fatal("DeliverOne() worked = false, want true")
				}
				if !slices.Equal(f.queue.claimedAt, []time.Time{now}) {
					t.Fatalf("claimedAt = %v, want [%v]", f.queue.claimedAt, now)
				}
				if tt.badPayload {
					if !errors.Is(err, email.ErrInvalidMailJob) {
						t.Fatalf("DeliverOne() error = %v, want %v", err, email.ErrInvalidMailJob)
					}
					if len(f.sender.sent) != 0 {
						t.Fatalf("sent count = %d, want 0", len(f.sender.sent))
					}
				} else {
					if !errors.Is(err, tt.sendErr) {
						t.Fatalf("DeliverOne() error = %v, want %v", err, tt.sendErr)
					}
					f.assertNoticeSent(t)
				}
				if tt.retryAfter != 0 {
					if len(f.queue.deleted) != 0 {
						t.Fatalf("deleted = %v, want empty", f.queue.deleted)
					}
					if !reflect.DeepEqual(f.queue.retriedJobs, []email.MailJob{f.job}) {
						t.Fatalf("retriedJobs = %+v, want [%+v]", f.queue.retriedJobs, f.job)
					}
					if !slices.Equal(f.queue.retriedAt, []time.Time{now.Add(tt.retryAfter)}) {
						t.Fatalf("retriedAt = %v, want [%v]", f.queue.retriedAt, now.Add(tt.retryAfter))
					}
				} else {
					if len(f.queue.retriedJobs) != 0 {
						t.Fatalf("retriedJobs = %v, want empty", f.queue.retriedJobs)
					}
					if !reflect.DeepEqual(f.queue.deleted, []email.MailJob{f.job}) {
						t.Fatalf("deleted = %+v, want [%+v]", f.queue.deleted, f.job)
					}
				}
			})
		})
	}
}

func TestDeliveryQueueErrors(t *testing.T) {
	t.Parallel()
	storageErr := errors.New("queue unavailable")
	temporary := &sendError{}
	permanent := &sendError{permanent: true}
	tests := []struct {
		name    string
		sendErr error
		retry   bool
	}{
		{name: "complete successful delivery"},
		{name: "discard permanent failure", sendErr: permanent},
		{name: "reschedule temporary failure", sendErr: temporary, retry: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newNoticeDelivery(t)
				now := time.Now().UTC()
				f.sender.err = tt.sendErr
				if tt.retry {
					f.queue.retryErr = storageErr
				} else {
					f.queue.deleteErr = storageErr
				}
				worked, err := f.delivery.DeliverOne(t.Context())
				if !worked {
					t.Fatal("DeliverOne() worked = false, want true")
				}
				if !errors.Is(err, storageErr) {
					t.Fatalf("DeliverOne() error = %v, want %v", err, storageErr)
				}
				if tt.sendErr != nil && !errors.Is(err, tt.sendErr) {
					t.Fatalf("DeliverOne() error = %v, want wrapped %v", err, tt.sendErr)
				}
				f.assertNoticeSent(t)
				if tt.retry {
					if !slices.Equal(f.queue.retriedAt, []time.Time{now.Add(time.Second)}) {
						t.Fatalf("retriedAt = %v, want [%v]", f.queue.retriedAt, now.Add(time.Second))
					}
				} else if !reflect.DeepEqual(f.queue.deleted, []email.MailJob{f.job}) {
					t.Fatalf("deleted = %+v, want [%+v]", f.queue.deleted, f.job)
				}
			})
		})
	}
}

func TestDeliveryClaimFailureDoesNotSend(t *testing.T) {
	t.Parallel()
	storageErr := errors.New("claim failed")
	for _, tt := range []struct {
		name     string
		claimErr error
		wantErr  error
	}{
		{name: "empty queue", claimErr: domain.ErrNotFound},
		{name: "storage failure", claimErr: storageErr, wantErr: storageErr},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newNoticeDelivery(t)
				f.queue.claimErr = tt.claimErr
				worked, err := f.delivery.DeliverOne(t.Context())
				if worked {
					t.Fatal("DeliverOne() worked = true, want false")
				}
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("DeliverOne() error = %v, want %v", err, tt.wantErr)
				}
				if len(f.sender.sent) != 0 {
					t.Fatalf("sent count = %d, want 0", len(f.sender.sent))
				}
			})
		})
	}
}

func TestDeliveryPreparationRetry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newNoticeDelivery(t)
		raw, hash, err := secret.NewPair()
		if err != nil {
			t.Fatal(err)
		}
		plain, err := json.Marshal(map[string]string{
			"Email":   f.user.Email,
			"Purpose": string(domain.VerifyEmail),
			"Token":   raw,
		})
		if err != nil {
			t.Fatal(err)
		}
		f.job.EncryptedPayload, err = f.cipher.Seal(plain)
		if err != nil {
			t.Fatal(err)
		}
		f.queue.job = f.job
		failure := errors.New("mark prepared failed")
		f.queue.prepareErr = failure
		now := time.Now().UTC()
		worked, err := f.delivery.DeliverOne(t.Context())
		if !worked {
			t.Fatal("DeliverOne() worked = false, want true")
		}
		if !errors.Is(err, failure) {
			t.Fatalf("DeliverOne() error = %v, want %v", err, failure)
		}
		if f.users.getByEmailCalls != 0 || f.users.getForUpdateByEmailCalls != 1 {
			t.Fatalf("user calls: get=%d getForUpdate=%d, want 0/1",
				f.users.getByEmailCalls, f.users.getForUpdateByEmailCalls)
		}
		wantTokens := []domain.AccountToken{{
			Hash:      hash,
			UserID:    f.user.ID,
			Purpose:   domain.VerifyEmail,
			CreatedAt: f.job.CreatedAt,
			ExpiresAt: f.job.ExpiresAt,
		}}
		if !reflect.DeepEqual(f.tokens.created, wantTokens) {
			t.Fatalf("created tokens = %+v, want %+v", f.tokens.created, wantTokens)
		}
		if !reflect.DeepEqual(f.queue.prepared, []domain.User{f.user}) {
			t.Fatalf("prepared = %+v, want [%+v]", f.queue.prepared, f.user)
		}
		if !reflect.DeepEqual(f.queue.retriedJobs, []email.MailJob{f.job}) {
			t.Fatalf("retriedJobs = %+v, want [%+v]", f.queue.retriedJobs, f.job)
		}
		if !slices.Equal(f.queue.retriedAt, []time.Time{now.Add(time.Second)}) {
			t.Fatalf("retriedAt = %v, want [%v]", f.queue.retriedAt, now.Add(time.Second))
		}
	})
}

func TestDeliveryCancellation(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newNoticeDelivery(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f.sender.err = context.Canceled
		f.sender.onSend = func(context.Context, email.Mail) { cancel() }
		worked, err := f.delivery.DeliverOne(ctx)
		if !worked {
			t.Fatal("DeliverOne() worked = false, want true")
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("DeliverOne() error = %v, want %v", err, context.Canceled)
		}
		if len(f.queue.deleted) != 0 {
			t.Fatalf("deleted = %v, want empty", f.queue.deleted)
		}
		if len(f.queue.retriedJobs) != 0 {
			t.Fatalf("retriedJobs = %v, want empty", f.queue.retriedJobs)
		}
	})
}
