package email_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"github.com/stretchr/testify/require"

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
	require.NoError(t, err)
	cipher, err := email.NewCipher([]byte("unit-delivery-encryption-key-at-least-32-bytes"))
	require.NoError(t, err)
	plain, err := json.Marshal(map[string]string{"Email": user.Email, "Purpose": "password_changed"})
	require.NoError(t, err)
	encrypted, err := cipher.Seal(plain)
	require.NoError(t, err)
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
	require.NoError(t, err)
	return f
}

func (f deliveryFixture) assertNoticeSent(t *testing.T) {
	t.Helper()
	require.Equal(t, 1, f.users.getByEmailCalls)
	require.Len(t, f.sender.sent, 1)
	mail := f.sender.sent[0]
	require.Equal(t, f.job.ID, mail.ID)
	require.True(t, mail.CreatedAt.Equal(f.job.CreatedAt))
	require.Equal(t, f.user.Email, mail.To)
	require.Equal(t, "Your Relay password was changed", mail.Subject)
	require.Contains(t, mail.Body, "All existing sessions were revoked")
	require.NotContains(t, mail.Body, "#token=")
}

func TestDeliverOne(t *testing.T) {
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
				require.True(t, worked)
				require.Equal(t, []time.Time{now}, f.queue.claimedAt)
				if tt.badPayload {
					require.ErrorIs(t, err, email.ErrInvalidMailJob)
					require.Empty(t, f.sender.sent)
				} else {
					require.ErrorIs(t, err, tt.sendErr)
					f.assertNoticeSent(t)
				}
				if tt.retryAfter != 0 {
					require.Empty(t, f.queue.deleted)
					require.Equal(t, []email.MailJob{f.job}, f.queue.retriedJobs)
					require.Equal(t, []time.Time{now.Add(tt.retryAfter)}, f.queue.retriedAt)
				} else {
					require.Empty(t, f.queue.retriedJobs)
					require.Equal(t, []email.MailJob{f.job}, f.queue.deleted)
				}
			})
		})
	}
}

func TestDeliveryQueueErrors(t *testing.T) {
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
				require.True(t, worked)
				require.ErrorIs(t, err, storageErr)
				if tt.sendErr != nil {
					require.ErrorIs(t, err, tt.sendErr)
				}
				f.assertNoticeSent(t)
				if tt.retry {
					require.Equal(t, []time.Time{now.Add(time.Second)}, f.queue.retriedAt)
				} else {
					require.Equal(t, []email.MailJob{f.job}, f.queue.deleted)
				}
			})
		})
	}
}

func TestDeliveryClaimFailureDoesNotSend(t *testing.T) {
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
			synctest.Test(t, func(t *testing.T) {
				f := newNoticeDelivery(t)
				f.queue.claimErr = tt.claimErr
				worked, err := f.delivery.DeliverOne(t.Context())
				require.False(t, worked)
				require.ErrorIs(t, err, tt.wantErr)
				require.Empty(t, f.sender.sent)
			})
		})
	}
}

func TestDeliveryPreparationRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newNoticeDelivery(t)
		raw, hash, err := secret.NewPair()
		require.NoError(t, err)
		plain, err := json.Marshal(map[string]string{
			"Email":   f.user.Email,
			"Purpose": string(domain.VerifyEmail),
			"Token":   raw,
		})
		require.NoError(t, err)
		f.job.EncryptedPayload, err = f.cipher.Seal(plain)
		require.NoError(t, err)
		f.queue.job = f.job
		failure := errors.New("mark prepared failed")
		f.queue.prepareErr = failure
		now := time.Now().UTC()
		worked, err := f.delivery.DeliverOne(t.Context())
		require.True(t, worked)
		require.ErrorIs(t, err, failure)
		require.Equal(t, 0, f.users.getByEmailCalls)
		require.Equal(t, 1, f.users.getForUpdateByEmailCalls)
		require.Equal(t, []domain.AccountToken{{
			Hash:      hash,
			UserID:    f.user.ID,
			Purpose:   domain.VerifyEmail,
			CreatedAt: f.job.CreatedAt,
			ExpiresAt: f.job.ExpiresAt,
		}}, f.tokens.created)
		require.Equal(t, []domain.User{f.user}, f.queue.prepared)
		require.Equal(t, []email.MailJob{f.job}, f.queue.retriedJobs)
		require.Equal(t, []time.Time{now.Add(time.Second)}, f.queue.retriedAt)
	})
}

func TestDeliveryCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newNoticeDelivery(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f.sender.err = context.Canceled
		f.sender.onSend = func(context.Context, email.Mail) { cancel() }
		worked, err := f.delivery.DeliverOne(ctx)
		require.True(t, worked)
		require.ErrorIs(t, err, context.Canceled)
		require.Empty(t, f.queue.deleted)
		require.Empty(t, f.queue.retriedJobs)
	})
}
