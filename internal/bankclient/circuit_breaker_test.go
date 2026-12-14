package bankclient

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"currency-rate-aggregator/internal/domain"
	"github.com/stretchr/testify/require"
)

type breakerTestClient struct {
	name  string
	calls atomic.Int64
	fn    func(context.Context, string, int64) (domain.CurrencyRate, error)
}

func (c *breakerTestClient) Name() string { return c.name }

func (c *breakerTestClient) FetchRate(ctx context.Context, currency string) (domain.CurrencyRate, error) {
	call := c.calls.Add(1)
	return c.fn(ctx, currency, call)
}

func TestCircuitBreakerClosedOpenHalfOpenClosed(t *testing.T) {
	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	inner := &breakerTestClient{name: "source", fn: func(_ context.Context, _ string, call int64) (domain.CurrencyRate, error) {
		if call <= 2 {
			return domain.CurrencyRate{}, domain.ErrBankUnavailable
		}
		return domain.CurrencyRate{Currency: "USD", Buy: 90, Sell: 91}, nil
	}}
	breaker := NewCircuitBreaker(inner, CircuitBreakerPolicy{FailureThreshold: 2, OpenTimeout: time.Minute})
	breaker.now = func() time.Time { return now }

	_, err := breaker.FetchRate(context.Background(), "USD")
	require.ErrorIs(t, err, domain.ErrBankUnavailable)
	require.Equal(t, circuitClosed, breaker.state)
	require.Equal(t, 1, breaker.failures)
	_, err = breaker.FetchRate(context.Background(), "USD")
	require.ErrorIs(t, err, domain.ErrBankUnavailable)
	require.Equal(t, circuitOpen, breaker.state)

	_, err = breaker.FetchRate(context.Background(), "USD")
	require.ErrorIs(t, err, ErrCircuitOpen)
	require.ErrorIs(t, err, domain.ErrBankUnavailable)
	require.Equal(t, int64(2), inner.calls.Load(), "open breaker should not call the source")

	now = now.Add(time.Minute)
	rate, err := breaker.FetchRate(context.Background(), "USD")
	require.NoError(t, err)
	require.Equal(t, domain.CurrencyCode("USD"), rate.Currency)
	require.Equal(t, circuitClosed, breaker.state)
	require.Equal(t, 0, breaker.failures)
	require.Equal(t, "source", breaker.Name())
}

func TestCircuitBreakerAllowsOnlyOneHalfOpenProbe(t *testing.T) {
	now := time.Now()
	entered := make(chan struct{})
	release := make(chan struct{})
	inner := &breakerTestClient{name: "source", fn: func(_ context.Context, _ string, call int64) (domain.CurrencyRate, error) {
		if call == 1 {
			return domain.CurrencyRate{}, domain.ErrBankUnavailable
		}
		close(entered)
		<-release
		return domain.CurrencyRate{Currency: "USD"}, nil
	}}
	breaker := NewCircuitBreaker(inner, CircuitBreakerPolicy{FailureThreshold: 1, OpenTimeout: time.Second})
	breaker.now = func() time.Time { return now }
	_, err := breaker.FetchRate(context.Background(), "USD")
	require.ErrorIs(t, err, domain.ErrBankUnavailable)
	now = now.Add(time.Second)

	probeDone := make(chan error, 1)
	go func() {
		_, err := breaker.FetchRate(context.Background(), "USD")
		probeDone <- err
	}()
	<-entered
	_, err = breaker.FetchRate(context.Background(), "USD")
	require.ErrorIs(t, err, ErrCircuitOpen)
	require.ErrorIs(t, err, domain.ErrBankUnavailable)
	require.Equal(t, int64(2), inner.calls.Load(), "concurrent half-open call must be rejected")
	close(release)
	require.NoError(t, <-probeDone)
	require.Equal(t, circuitClosed, breaker.state)
}

func TestCircuitBreakerFailedProbeReopens(t *testing.T) {
	now := time.Now()
	inner := &breakerTestClient{name: "source", fn: func(_ context.Context, _ string, call int64) (domain.CurrencyRate, error) {
		if call < 3 {
			return domain.CurrencyRate{}, domain.ErrBankUnavailable
		}
		return domain.CurrencyRate{Currency: "USD"}, nil
	}}
	breaker := NewCircuitBreaker(inner, CircuitBreakerPolicy{FailureThreshold: 1, OpenTimeout: time.Second})
	breaker.now = func() time.Time { return now }
	_, err := breaker.FetchRate(context.Background(), "USD")
	require.ErrorIs(t, err, domain.ErrBankUnavailable)
	now = now.Add(time.Second)
	_, err = breaker.FetchRate(context.Background(), "USD")
	require.ErrorIs(t, err, domain.ErrBankUnavailable)
	require.Equal(t, circuitOpen, breaker.state)
	_, err = breaker.FetchRate(context.Background(), "USD")
	require.ErrorIs(t, err, ErrCircuitOpen)
	now = now.Add(time.Second)
	_, err = breaker.FetchRate(context.Background(), "USD")
	require.NoError(t, err)
	require.Equal(t, circuitClosed, breaker.state)
}

func TestCircuitBreakerPermanentErrorsAndCallerCancellationDoNotTrip(t *testing.T) {
	inner := &breakerTestClient{name: "source", fn: func(_ context.Context, _ string, call int64) (domain.CurrencyRate, error) {
		switch call {
		case 1:
			return domain.CurrencyRate{}, domain.ErrCurrencyNotFound
		case 2:
			return domain.CurrencyRate{}, domain.ErrInvalidCurrencyCode
		default:
			return domain.CurrencyRate{}, domain.ErrBankUnavailable
		}
	}}
	breaker := NewCircuitBreaker(inner, CircuitBreakerPolicy{FailureThreshold: 1})
	_, err := breaker.FetchRate(context.Background(), "USD")
	require.ErrorIs(t, err, domain.ErrCurrencyNotFound)
	require.Equal(t, circuitClosed, breaker.state)
	_, err = breaker.FetchRate(context.Background(), "USD")
	require.ErrorIs(t, err, domain.ErrInvalidCurrencyCode)
	require.Equal(t, circuitClosed, breaker.state)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = breaker.FetchRate(ctx, "USD")
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, int64(2), inner.calls.Load(), "pre-canceled request must not call the source")
	require.Equal(t, circuitClosed, breaker.state)

	_, err = breaker.FetchRate(context.Background(), "USD")
	require.ErrorIs(t, err, domain.ErrBankUnavailable)
	require.Equal(t, circuitOpen, breaker.state)
}

func TestCircuitBreakerCanceledHalfOpenProbeReleasesReservation(t *testing.T) {
	now := time.Now()
	probeStarted := make(chan struct{})
	inner := &breakerTestClient{name: "source", fn: func(ctx context.Context, _ string, call int64) (domain.CurrencyRate, error) {
		if call == 1 {
			return domain.CurrencyRate{}, domain.ErrBankUnavailable
		}
		close(probeStarted)
		<-ctx.Done()
		return domain.CurrencyRate{}, ctx.Err()
	}}
	breaker := NewCircuitBreaker(inner, CircuitBreakerPolicy{FailureThreshold: 1, OpenTimeout: time.Second})
	breaker.now = func() time.Time { return now }
	_, err := breaker.FetchRate(context.Background(), "USD")
	require.ErrorIs(t, err, domain.ErrBankUnavailable)
	now = now.Add(time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	probeDone := make(chan error, 1)
	go func() {
		_, err := breaker.FetchRate(ctx, "USD")
		probeDone <- err
	}()
	<-probeStarted
	cancel()
	require.ErrorIs(t, <-probeDone, context.Canceled)
	require.Equal(t, circuitOpen, breaker.state)
	require.False(t, breaker.probeInFlight)
}

func TestCircuitBreakerIgnoresStaleClosedGenerationResults(t *testing.T) {
	now := time.Now()
	oldStarted := make(chan struct{})
	oldRelease := make(chan struct{})
	probeStarted := make(chan struct{})
	probeRelease := make(chan struct{})
	inner := &breakerTestClient{name: "source", fn: func(_ context.Context, _ string, call int64) (domain.CurrencyRate, error) {
		switch call {
		case 1:
			close(oldStarted)
			<-oldRelease
			return domain.CurrencyRate{Currency: "USD"}, nil
		case 2, 3:
			return domain.CurrencyRate{}, domain.ErrBankUnavailable
		case 4:
			close(probeStarted)
			<-probeRelease
			return domain.CurrencyRate{}, domain.ErrBankUnavailable
		default:
			return domain.CurrencyRate{}, errors.New("unexpected source call")
		}
	}}
	breaker := NewCircuitBreaker(inner, CircuitBreakerPolicy{FailureThreshold: 1, OpenTimeout: time.Second})
	breaker.now = func() time.Time { return now }
	oldDone := make(chan error, 1)
	go func() {
		_, err := breaker.FetchRate(context.Background(), "USD")
		oldDone <- err
	}()
	<-oldStarted
	_, err := breaker.FetchRate(context.Background(), "USD")
	require.ErrorIs(t, err, domain.ErrBankUnavailable)
	now = now.Add(time.Second)
	_, err = breaker.FetchRate(context.Background(), "USD")
	require.ErrorIs(t, err, domain.ErrBankUnavailable)
	now = now.Add(time.Second)
	probeDone := make(chan error, 1)
	go func() {
		_, err := breaker.FetchRate(context.Background(), "USD")
		probeDone <- err
	}()
	<-probeStarted
	close(oldRelease)
	require.NoError(t, <-oldDone)
	_, err = breaker.FetchRate(context.Background(), "USD")
	require.ErrorIs(t, err, ErrCircuitOpen, "stale success must not release a newer half-open probe")
	require.Equal(t, int64(4), inner.calls.Load())
	close(probeRelease)
	require.ErrorIs(t, <-probeDone, domain.ErrBankUnavailable)
	require.Equal(t, circuitOpen, breaker.state)
}

func TestCircuitBreakerDefaultsAndNilClient(t *testing.T) {
	breaker := NewCircuitBreaker(nil, CircuitBreakerPolicy{})
	require.Equal(t, defaultCircuitFailureThreshold, breaker.policy.FailureThreshold)
	require.Equal(t, defaultCircuitOpenTimeout, breaker.policy.OpenTimeout)
	require.Equal(t, unknownBankName, breaker.Name())
	_, err := breaker.FetchRate(context.Background(), "USD")
	require.ErrorIs(t, err, domain.ErrBankUnavailable)
}
