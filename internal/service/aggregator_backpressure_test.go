package service

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"currency-rate-aggregator/internal/bankclient"
	"currency-rate-aggregator/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestAggregatorRejectsFreshRequestAtInFlightLimitAndServesCacheHit(t *testing.T) {
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	client := &backpressureClient{started: started, release: release}
	cache := backpressureCache{
		"EUR": {
			Currency: "EUR",
			BestBuy:  domain.CurrencyRate{Currency: "EUR", Bank: "Cached Bank", Buy: 99, Sell: 100},
		},
	}
	aggregator := NewAggregatorWithCache([]bankclient.BankClient{client}, cache, WithMaxInFlightRequests(1))

	firstDone := make(chan error, 1)
	go func() {
		_, err := aggregator.FetchRates(context.Background(), "USD")
		firstDone <- err
	}()
	awaitStarted(t, started)

	_, err := aggregator.RefreshRates(context.Background(), "USD")
	require.ErrorIs(t, err, ErrOverloaded)
	require.EqualValues(t, 1, client.calls.Load(), "rejected fresh requests must not spawn bank calls")

	cached, err := aggregator.FetchRates(context.Background(), "EUR")
	require.NoError(t, err, "cache hits should bypass fresh-request admission")
	require.Equal(t, "Cached Bank", cached.BestBuy.Bank)
	require.EqualValues(t, 1, client.calls.Load())

	close(release)
	require.NoError(t, awaitError(t, firstDone))
	_, err = aggregator.RefreshRates(context.Background(), "USD")
	require.NoError(t, err, "admission should recover after the active aggregation completes")
	require.EqualValues(t, 2, client.calls.Load())
}

func TestAggregatorReleasesAdmissionAfterCancellationAndFetchError(t *testing.T) {
	t.Run("cancellation", func(t *testing.T) {
		started := make(chan struct{}, 2)
		client := &backpressureClient{started: started, cancelFirst: true}
		aggregator := NewAggregator([]bankclient.BankClient{client}, WithMaxInFlightRequests(1))
		ctx, cancel := context.WithCancel(context.Background())
		firstDone := make(chan error, 1)
		go func() {
			_, err := aggregator.FetchRates(ctx, "USD")
			firstDone <- err
		}()
		awaitStarted(t, started)
		_, err := aggregator.RefreshRates(context.Background(), "USD")
		require.ErrorIs(t, err, ErrOverloaded)
		cancel()
		require.ErrorIs(t, awaitError(t, firstDone), context.Canceled)
		_, err = aggregator.RefreshRates(context.Background(), "USD")
		require.NoError(t, err, "cancellation should release the in-flight admission token")
		require.EqualValues(t, 2, client.calls.Load())
	})

	t.Run("source error", func(t *testing.T) {
		client := &backpressureClient{failFirst: true}
		aggregator := NewAggregator([]bankclient.BankClient{client}, WithMaxInFlightRequests(1))
		_, err := aggregator.RefreshRates(context.Background(), "USD")
		require.ErrorIs(t, err, ErrNoRatesAvailable)
		_, err = aggregator.RefreshRates(context.Background(), "USD")
		require.NoError(t, err, "a source error should release the in-flight admission token")
		require.EqualValues(t, 2, client.calls.Load())
	})
}

func TestAggregatorReleasesAdmissionAfterStoreError(t *testing.T) {
	client := &backpressureClient{}
	store := &backpressureStore{}
	aggregator := NewAggregatorWithCacheAndStore([]bankclient.BankClient{client}, nil, store, WithMaxInFlightRequests(1))
	_, err := aggregator.RefreshRates(context.Background(), "USD")
	require.ErrorIs(t, err, errBackpressureStore)
	_, err = aggregator.RefreshRates(context.Background(), "USD")
	require.NoError(t, err, "a store error should release the in-flight admission token")
	require.EqualValues(t, 2, client.calls.Load())
}

func awaitStarted(t *testing.T, started <-chan struct{}) {
	t.Helper()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for source fetch to start")
	}
}

func awaitError(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for aggregation")
		return nil
	}
}

type backpressureClient struct {
	calls       atomic.Int32
	started     chan<- struct{}
	release     <-chan struct{}
	cancelFirst bool
	failFirst   bool
}

func (c *backpressureClient) Name() string { return "Backpressure Bank" }

func (c *backpressureClient) FetchRate(ctx context.Context, currency string) (domain.CurrencyRate, error) {
	call := c.calls.Add(1)
	if c.started != nil {
		c.started <- struct{}{}
	}
	if c.cancelFirst && call == 1 {
		<-ctx.Done()
		return domain.CurrencyRate{}, ctx.Err()
	}
	if c.failFirst && call == 1 {
		return domain.CurrencyRate{}, domain.ErrBankUnavailable
	}
	if c.release != nil {
		select {
		case <-ctx.Done():
			return domain.CurrencyRate{}, ctx.Err()
		case <-c.release:
		}
	}
	return domain.CurrencyRate{Currency: domain.CurrencyCode(currency), Bank: c.Name(), Buy: 91, Sell: 92}, nil
}

type backpressureCache map[string]domain.RateResult

func (c backpressureCache) Get(currency string) (domain.RateResult, bool) {
	result, ok := c[currency]
	return result, ok
}

func (c backpressureCache) Set(currency string, result domain.RateResult) { c[currency] = result }

var errBackpressureStore = errors.New("backpressure test store failure")

type backpressureStore struct{ calls atomic.Int32 }

func (s *backpressureStore) SaveRates(context.Context, []domain.CurrencyRate) error {
	if s.calls.Add(1) == 1 {
		return errBackpressureStore
	}
	return nil
}
