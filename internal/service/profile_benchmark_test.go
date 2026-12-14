package service_test

import (
	"context"
	"testing"
	"time"

	"currency-rate-aggregator/internal/bankclient"
	"currency-rate-aggregator/internal/service"
)

// BenchmarkRefreshRates is an offline, reproducible application workload:
// concurrent aggregation with two healthy sources and one unavailable source.
// RefreshRates always bypasses cache; fixture construction isn't timed.
func BenchmarkRefreshRates(b *testing.B) {
	clients := bankclient.DefaultMockBanks(time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC))
	aggregator := service.NewAggregator(clients, service.WithMaxConcurrentFetches(4))
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			result, err := aggregator.RefreshRates(ctx, "USD")
			if err != nil || len(result.Sources) != 2 {
				b.Errorf("unexpected aggregation: %v, sources=%d", err, len(result.Sources))
				return
			}
		}
	})
}
