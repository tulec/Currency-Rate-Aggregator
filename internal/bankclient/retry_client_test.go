package bankclient

import (
	"context"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"currency-rate-aggregator/internal/domain"
	"github.com/stretchr/testify/require"
)

type retryTestClient struct {
	name  string
	calls int
	fn    func(context.Context, string, int) (domain.CurrencyRate, error)
}

func (c *retryTestClient) Name() string { return c.name }

func (c *retryTestClient) FetchRate(ctx context.Context, currency string) (domain.CurrencyRate, error) {
	c.calls++
	return c.fn(ctx, currency, c.calls)
}

func TestRetryClientRetriesTemporaryFailuresWithCappedJitter(t *testing.T) {
	wantRate := domain.CurrencyRate{Currency: "USD", Buy: 91, Sell: 92}
	inner := &retryTestClient{name: "source", fn: func(_ context.Context, _ string, call int) (domain.CurrencyRate, error) {
		if call < 4 {
			return domain.CurrencyRate{}, domain.ErrBankUnavailable
		}
		return wantRate, nil
	}}
	client := NewRetryClient(inner, RetryPolicy{
		Attempts: 4, BaseDelay: 100 * time.Millisecond, MaxDelay: 250 * time.Millisecond, AttemptTimeout: time.Second,
	})
	var limits, delays []time.Duration
	client.random = func(limit time.Duration) time.Duration {
		limits = append(limits, limit)
		return limit - time.Nanosecond
	}
	client.sleep = func(_ context.Context, delay time.Duration) error {
		delays = append(delays, delay)
		return nil
	}

	rate, err := client.FetchRate(context.Background(), "USD")
	require.NoError(t, err)
	require.Equal(t, wantRate, rate)
	require.Equal(t, 4, inner.calls)
	require.Equal(t, []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 250 * time.Millisecond}, limits)
	require.Equal(t, []time.Duration{100*time.Millisecond - time.Nanosecond, 200*time.Millisecond - time.Nanosecond, 250*time.Millisecond - time.Nanosecond}, delays)
}

func TestRetryClientDoesNotRetryPermanentOrInvalidErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "invalid currency", err: domain.ErrInvalidCurrencyCode},
		{name: "currency missing", err: domain.ErrCurrencyNotFound},
		{name: "malformed response", err: errCBRMalformedResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inner := &retryTestClient{name: "source", fn: func(context.Context, string, int) (domain.CurrencyRate, error) {
				return domain.CurrencyRate{}, tc.err
			}}
			client := NewRetryClient(inner, RetryPolicy{Attempts: 5})
			client.sleep = func(context.Context, time.Duration) error { t.Fatal("unexpected retry delay"); return nil }
			_, err := client.FetchRate(context.Background(), "bad")
			require.ErrorIs(t, err, tc.err)
			require.Equal(t, 1, inner.calls)
		})
	}
}

func TestRetryClientHTTPStatusClassification(t *testing.T) {
	for _, tc := range []struct {
		status    int
		wantCalls int32
	}{
		{status: http.StatusBadRequest, wantCalls: 1},
		{status: http.StatusUnauthorized, wantCalls: 1},
		{status: http.StatusRequestTimeout, wantCalls: 2},
		{status: http.StatusTooManyRequests, wantCalls: 2},
		{status: http.StatusBadGateway, wantCalls: 2},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				w.WriteHeader(tc.status)
			}))
			defer server.Close()
			inner := NewCBRClient(server.URL, server.Client())
			client := NewRetryClient(inner, RetryPolicy{Attempts: 2, BaseDelay: time.Nanosecond})
			client.random = func(time.Duration) time.Duration { return 0 }
			client.sleep = func(context.Context, time.Duration) error { return nil }
			_, err := client.FetchRate(context.Background(), "USD")
			require.ErrorIs(t, err, domain.ErrBankUnavailable)
			require.Equal(t, tc.wantCalls, requests.Load())
		})
	}
}

func TestRetryClientUsesAttemptTimeoutAndRetriesDeadline(t *testing.T) {
	inner := &retryTestClient{name: "source", fn: func(ctx context.Context, _ string, call int) (domain.CurrencyRate, error) {
		deadline, ok := ctx.Deadline()
		require.True(t, ok)
		require.True(t, time.Until(deadline) <= 500*time.Millisecond)
		if call == 2 {
			return domain.CurrencyRate{Currency: "USD"}, nil
		}
		<-ctx.Done()
		return domain.CurrencyRate{}, errors.Join(domain.ErrBankUnavailable, ctx.Err())
	}}
	client := NewRetryClient(inner, RetryPolicy{Attempts: 2, BaseDelay: time.Nanosecond, AttemptTimeout: 20 * time.Millisecond})
	client.random = func(time.Duration) time.Duration { return 0 }
	client.sleep = func(context.Context, time.Duration) error { return nil }
	_, err := client.FetchRate(context.Background(), "USD")
	require.NoError(t, err)
	require.Equal(t, 2, inner.calls)
}

func TestRetryClientCancellationStopsBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	inner := &retryTestClient{name: "source", fn: func(ctx context.Context, _ string, _ int) (domain.CurrencyRate, error) {
		<-ctx.Done()
		return domain.CurrencyRate{}, ctx.Err()
	}}
	client := NewRetryClient(inner, RetryPolicy{Attempts: 4})
	go func() {
		time.Sleep(10 * time.Millisecond)
		cancel()
	}()
	_, err := client.FetchRate(ctx, "USD")
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, inner.calls)
}

func TestSleepContextStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(10 * time.Millisecond)
		cancel()
	}()
	require.ErrorIs(t, sleepContext(ctx, time.Second), context.Canceled)
}

func TestRetryClientStopsAfterExhaustionAndDoesNotSleep(t *testing.T) {
	inner := &retryTestClient{name: "source", fn: func(context.Context, string, int) (domain.CurrencyRate, error) {
		return domain.CurrencyRate{}, domain.ErrBankUnavailable
	}}
	client := NewRetryClient(inner, RetryPolicy{Attempts: 2, BaseDelay: time.Nanosecond})
	sleeps := 0
	client.random = func(time.Duration) time.Duration { return 0 }
	client.sleep = func(context.Context, time.Duration) error {
		sleeps++
		return nil
	}
	_, err := client.FetchRate(context.Background(), "USD")
	require.ErrorIs(t, err, domain.ErrBankUnavailable)
	require.Equal(t, 2, inner.calls)
	require.Equal(t, 1, sleeps)
}

func TestRetryClientNameAndDefaults(t *testing.T) {
	inner := &retryTestClient{name: "source", fn: func(context.Context, string, int) (domain.CurrencyRate, error) { return domain.CurrencyRate{}, nil }}
	client := NewRetryClient(inner, RetryPolicy{})
	require.Equal(t, "source", client.Name())
	require.Equal(t, defaultRetryAttempts, client.policy.Attempts)
	require.Equal(t, defaultRetryBaseDelay, client.policy.BaseDelay)
	require.Equal(t, defaultRetryMaxDelay, client.policy.MaxDelay)
	require.Equal(t, defaultAttemptTimeout, client.policy.AttemptTimeout)
	require.True(t, isTemporaryBankError(errors.Join(domain.ErrBankUnavailable, errors.New("temporary"))))
	require.False(t, isTemporaryBankError(errors.Join(domain.ErrBankUnavailable, x509.UnknownAuthorityError{})))
	for i := 0; i < 100; i++ {
		delay := client.random(100 * time.Millisecond)
		require.GreaterOrEqual(t, delay, time.Duration(0))
		require.Less(t, delay, 100*time.Millisecond)
	}
}

func TestRetryClientDoesNotRetryMalformedRequestURL(t *testing.T) {
	client := NewRetryClient(NewCBRClient("http://[::1", nil), RetryPolicy{Attempts: 5})
	client.sleep = func(context.Context, time.Duration) error { t.Fatal("unexpected retry delay"); return nil }
	_, err := client.FetchRate(context.Background(), "USD")
	require.ErrorIs(t, err, domain.ErrBankUnavailable)
	require.False(t, isTemporaryBankError(err))
}
