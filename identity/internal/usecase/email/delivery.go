package email

import (
	"context"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/horizoonn/relay/platform/pkg/configval"

	"github.com/horizoonn/relay/identity/internal/domain"
)

const (
	maxDeliveryAttempts  = 24
	maxBackoffShift      = 8
	cleanupDeleteTimeout = 5 * time.Second
)

type Delivery struct {
	queue  MailQueue
	users  DeliveryUsers
	tokens DeliveryTokens
	tx     Transactor
	cipher *Cipher
	sender Sender
	origin string
}

func NewDelivery(
	queue MailQueue,
	users DeliveryUsers,
	tokens DeliveryTokens,
	tx Transactor,
	cipher *Cipher,
	sender Sender,
	origin string,
) (*Delivery, error) {
	if queue == nil || users == nil || tokens == nil || tx == nil || cipher == nil || sender == nil {
		return nil, errors.New("email delivery requires all dependencies")
	}
	if err := configval.HTTPSOrigin(origin); err != nil {
		return nil, errors.New("email links require a configured HTTPS origin")
	}
	return &Delivery{
		queue:  queue,
		users:  users,
		tokens: tokens,
		tx:     tx,
		cipher: cipher,
		sender: sender,
		origin: origin,
	}, nil
}

func (d *Delivery) DeliverOne(ctx context.Context) (bool, error) {
	job, err := d.queue.ClaimEmailJob(ctx, time.Now().UTC())
	if errors.Is(err, domain.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("load next email delivery: %w", err)
	}
	err = d.deliver(ctx, job)
	if err == nil {
		deleteCtx := ctx
		if ctx.Err() != nil {
			var cancel context.CancelFunc
			deleteCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), cleanupDeleteTimeout)
			defer cancel()
		}
		if deleteErr := d.queue.DeleteEmailJob(deleteCtx, job); deleteErr != nil {
			return true, fmt.Errorf("complete email delivery: %w", deleteErr)
		}
		return true, nil
	}
	if ctx.Err() != nil {
		return true, fmt.Errorf("deliver email: %w", ctx.Err())
	}
	if failure, ok := errors.AsType[DeliveryFailure](err); errors.Is(err, ErrInvalidMailJob) || (ok && failure.Permanent()) {
		if deleteErr := d.queue.DeleteEmailJob(ctx, job); deleteErr != nil {
			return true, errors.Join(err, fmt.Errorf("discard email job: %w", deleteErr))
		}
		return true, err
	}
	delay := time.Second * time.Duration(1<<min(max(job.Attempts-1, 0), maxBackoffShift))
	if retryErr := d.queue.RetryEmailJob(ctx, job, time.Now().UTC().Add(delay)); retryErr != nil {
		return true, errors.Join(err, fmt.Errorf("retry email job: %w", retryErr))
	}
	return true, err
}

func (d *Delivery) deliver(ctx context.Context, job MailJob) error {
	if !time.Now().UTC().Before(job.ExpiresAt) || job.Attempts > maxDeliveryAttempts {
		return nil
	}
	payload, hash, err := d.decodePayload(job.EncryptedPayload)
	if err != nil {
		return err
	}
	if payload.Purpose == passwordChangedMail {
		return d.deliverNotice(ctx, job, payload)
	}
	if job.PreparedUserID == uuid.Nil() {
		if prepareErr := d.prepare(ctx, job, payload, hash); prepareErr != nil {
			if errors.Is(prepareErr, domain.ErrNotFound) {
				return nil
			}
			return fmt.Errorf("prepare account email: %w", prepareErr)
		}
	}
	token, err := d.tokens.GetAccountToken(ctx, hash)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load email account token: %w", err)
	}
	if !matchesMailJob(token, job, domain.AccountTokenPurpose(payload.Purpose), hash, time.Now().UTC()) {
		return nil
	}
	if err := d.sender.Send(ctx, buildActionMail(d.origin, job, payload)); err != nil {
		return fmt.Errorf("send account email: %w", err)
	}
	return nil
}

func (d *Delivery) prepare(
	ctx context.Context,
	job MailJob,
	payload mailPayload,
	hash [32]byte,
) error {
	return d.tx.WithinTransaction(ctx, func(ctx context.Context) error {
		user, err := d.users.GetUserForUpdateByEmail(ctx, payload.Email)
		if err != nil {
			return fmt.Errorf("lock email recipient: %w", err)
		}
		if user.State != domain.UserActive ||
			user.Email != payload.Email ||
			(payload.Purpose == string(domain.VerifyEmail) && user.EmailVerifiedAt != nil) {
			return domain.ErrNotFound
		}
		if payload.Purpose == string(domain.ResetPassword) {
			changedAt, err := d.users.GetPasswordUpdatedAt(ctx, user.ID)
			if err != nil {
				return fmt.Errorf("load recipient password change time: %w", err)
			}
			if changedAt.After(job.CreatedAt) {
				return domain.ErrNotFound
			}
		}
		token := domain.AccountToken{
			Hash:      hash,
			UserID:    user.ID,
			Purpose:   domain.AccountTokenPurpose(payload.Purpose),
			CreatedAt: job.CreatedAt,
			ExpiresAt: job.ExpiresAt,
		}
		if err := token.Validate(); err != nil {
			return fmt.Errorf("validate prepared account token: %w", err)
		}
		if err := d.tokens.CreateAccountToken(ctx, token); err != nil {
			return fmt.Errorf("persist email account token: %w", err)
		}
		if err := d.queue.MarkEmailJobPrepared(ctx, job, user); err != nil {
			return fmt.Errorf("mark email delivery prepared: %w", err)
		}
		return nil
	})
}

func matchesMailJob(
	token domain.AccountToken,
	job MailJob,
	purpose domain.AccountTokenPurpose,
	hash [32]byte,
	now time.Time,
) bool {
	return token.Hash == hash &&
		token.Purpose == purpose &&
		token.CreatedAt.Equal(job.CreatedAt) &&
		token.ExpiresAt.Equal(job.ExpiresAt) &&
		(job.PreparedUserID == uuid.Nil() || token.UserID == job.PreparedUserID) &&
		token.Active(now)
}

func (d *Delivery) deliverNotice(ctx context.Context, job MailJob, payload mailPayload) error {
	user, err := d.users.GetUserByEmail(ctx, payload.Email)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load password change recipient: %w", err)
	}
	if user.Email != payload.Email {
		return ErrInvalidMailJob
	}
	if err := d.sender.Send(ctx, buildPasswordChangedMail(job, payload.Email)); err != nil {
		return fmt.Errorf("send password change notice: %w", err)
	}
	return nil
}
