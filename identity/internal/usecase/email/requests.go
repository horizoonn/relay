package email

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"time"
	"uuid"

	"github.com/horizoonn/relay/identity/internal/domain"
	identitylimit "github.com/horizoonn/relay/identity/internal/ratelimit"
	"github.com/horizoonn/relay/identity/internal/secret"
)

type Requests struct {
	queue   EmailQueue
	cipher  *Cipher
	limiter RateLimiter
}

func NewRequests(queue EmailQueue, cipher *Cipher, limiter RateLimiter) (*Requests, error) {
	if queue == nil || cipher == nil || limiter == nil {
		return nil, errors.New("email requests require queue, cipher and rate limiter")
	}
	return &Requests{
		queue:   queue,
		cipher:  cipher,
		limiter: limiter,
	}, nil
}

func (r *Requests) RequestVerification(ctx context.Context, address string) error {
	return r.request(ctx, address, domain.VerifyEmail, true)
}

func (r *Requests) RequestPasswordReset(ctx context.Context, address string) error {
	return r.request(ctx, address, domain.ResetPassword, true)
}

func (r *Requests) QueueVerification(ctx context.Context, address string) error {
	return r.request(ctx, address, domain.VerifyEmail, false)
}

func (r *Requests) request(
	ctx context.Context,
	address string,
	purpose domain.AccountTokenPurpose,
	limit bool,
) error {
	normalized, err := domain.NormalizeEmail(address)
	if err != nil {
		return err
	}
	if limit {
		if limitErr := r.limiter.Allow(ctx, identitylimit.EmailAccount, normalized); limitErr != nil {
			return fmt.Errorf("limit account email request: %w", limitErr)
		}
	}
	token, err := secret.Generate()
	if err != nil {
		return fmt.Errorf("generate account email token: %w", err)
	}
	return r.enqueue(ctx, mailPayload{
		Email:   normalized,
		Purpose: string(purpose),
		Token:   token,
	}, purpose.Lifetime())
}

func (r *Requests) QueuePasswordChanged(ctx context.Context, address string) error {
	normalized, err := domain.NormalizeEmail(address)
	if err != nil {
		return err
	}
	return r.enqueue(ctx, mailPayload{
		Email:   normalized,
		Purpose: passwordChangedMail,
	}, passwordChangedMailLifetime)
}

func (r *Requests) enqueue(ctx context.Context, payload mailPayload, lifetime time.Duration) error {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode email payload: %w", err)
	}
	encrypted, err := r.cipher.Seal(encoded)
	if err != nil {
		return fmt.Errorf("encrypt email payload: %w", err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	job := MailJob{
		ID:               uuid.NewV7(),
		EncryptedPayload: encrypted,
		CreatedAt:        now,
		ExpiresAt:        now.Add(lifetime),
	}
	if queueErr := r.queue.CreateEmailJob(ctx, job); queueErr != nil {
		return fmt.Errorf("enqueue email job: %w", queueErr)
	}
	return nil
}
