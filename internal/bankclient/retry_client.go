package bankclient

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"time"

	"currency-rate-aggregator/internal/domain"
)

// RetryPolicy controls retries made by RetryClient. Attempts includes the
// initial request. Zero values are replaced with conservative defaults.
type RetryPolicy struct {
	Attempts       int
	BaseDelay      time.Duration
	MaxDelay       time.Duration
	AttemptTimeout time.Duration
}

const (
	defaultRetryAttempts  = 3
	defaultRetryBaseDelay = 100 * time.Millisecond
	defaultRetryMaxDelay  = 2 * time.Second
	defaultAttemptTimeout = 10 * time.Second
)

// RetryClient retries temporary source failures with bounded exponential
// backoff and full jitter.
type RetryClient struct {
	client BankClient
	policy RetryPolicy
	sleep  func(context.Context, time.Duration) error
	random func(time.Duration) time.Duration
}

// NewRetryClient wraps client with retry behavior. Attempts includes the
// first call. Non-positive policy values use safe defaults.
func NewRetryClient(client BankClient, policy RetryPolicy) *RetryClient {
	if policy.Attempts <= 0 {
		policy.Attempts = defaultRetryAttempts
	}
	if policy.BaseDelay <= 0 {
		policy.BaseDelay = defaultRetryBaseDelay
	}
	if policy.MaxDelay <= 0 {
		policy.MaxDelay = defaultRetryMaxDelay
	}
	if policy.MaxDelay < policy.BaseDelay {
		policy.MaxDelay = policy.BaseDelay
	}
	if policy.AttemptTimeout <= 0 {
		policy.AttemptTimeout = defaultAttemptTimeout
	}
	return &RetryClient{
		client: client,
		policy: policy,
		sleep:  sleepContext,
		random: func(limit time.Duration) time.Duration {
			if limit <= 1 {
				return 0
			}
			return time.Duration(rand.Int63n(int64(limit)))
		},
	}
}

func (c *RetryClient) Name() string {
	if c == nil || c.client == nil {
		return unknownBankName
	}
	return c.client.Name()
}

func (c *RetryClient) FetchRate(ctx context.Context, currency string) (domain.CurrencyRate, error) {
	if err := ctx.Err(); err != nil {
		return domain.CurrencyRate{}, err
	}
	if c == nil || c.client == nil {
		return domain.CurrencyRate{}, domain.ErrBankUnavailable
	}

	var lastErr error
	for attempt := 0; attempt < c.policy.Attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return domain.CurrencyRate{}, err
		}
		attemptCtx, cancel := context.WithTimeout(ctx, c.policy.AttemptTimeout)
		rate, err := c.client.FetchRate(attemptCtx, currency)
		cancel()
		if err == nil {
			return rate, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return domain.CurrencyRate{}, ctx.Err()
		}
		if attempt == c.policy.Attempts-1 || !isTemporaryBankError(err) {
			return domain.CurrencyRate{}, err
		}
		delay := c.backoff(attempt)
		if c.random != nil {
			delay = c.random(delay)
			if delay < 0 {
				delay = 0
			}
			if delay > c.policy.MaxDelay {
				delay = c.policy.MaxDelay
			}
		}
		if c.sleep != nil {
			if err := c.sleep(ctx, delay); err != nil {
				return domain.CurrencyRate{}, err
			}
		}
	}
	return domain.CurrencyRate{}, lastErr
}

func (c *RetryClient) backoff(retry int) time.Duration {
	delay := c.policy.BaseDelay
	for i := 0; i < retry && delay < c.policy.MaxDelay; i++ {
		if delay > c.policy.MaxDelay/2 {
			return c.policy.MaxDelay
		}
		delay *= 2
	}
	if delay > c.policy.MaxDelay {
		return c.policy.MaxDelay
	}
	return delay
}

func sleepContext(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// bankHTTPStatusError retains the historical ErrBankUnavailable classification
// while allowing the retry decorator to distinguish permanent 4xx responses.
type bankHTTPStatusError struct {
	source string
	status int
}

func (e *bankHTTPStatusError) Error() string {
	return fmt.Sprintf("%s returned HTTP %d: %v", e.source, e.status, domain.ErrBankUnavailable)
}

func (e *bankHTTPStatusError) Unwrap() error { return domain.ErrBankUnavailable }

func newBankHTTPStatusError(source string, status int) error {
	return &bankHTTPStatusError{source: source, status: status}
}

type permanentBankError struct{ err error }

func (e *permanentBankError) Error() string { return e.err.Error() }

func (e *permanentBankError) Unwrap() error { return e.err }

func markBankErrorPermanent(err error) error {
	return &permanentBankError{err: err}
}

func isTemporaryBankError(err error) bool {
	if err == nil {
		return false
	}
	var permanentErr *permanentBankError
	if errors.As(err, &permanentErr) {
		return false
	}
	var unknownAuthority x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var certificateInvalid x509.CertificateInvalidError
	if errors.As(err, &unknownAuthority) || errors.As(err, &hostname) || errors.As(err, &certificateInvalid) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if !errors.Is(err, domain.ErrBankUnavailable) {
		return false
	}
	var statusErr *bankHTTPStatusError
	if errors.As(err, &statusErr) {
		status := statusErr.status
		return status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= http.StatusInternalServerError
	}
	return true
}
