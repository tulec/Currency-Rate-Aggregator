package service_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"runtime"
	"testing"
	"time"

	"currency-rate-aggregator/internal/bankclient"
	"currency-rate-aggregator/internal/domain"
	"currency-rate-aggregator/internal/service"
)

// BenchmarkSchedulerExperiment holds offered concurrency (8 requests) and source
// count (8) fixed, varying only CPU parallelism and the global source-call limit.
// CPU and simulated I/O workloads intentionally expose different scheduler costs.
func BenchmarkSchedulerExperiment(b *testing.B) {
	for _, workload := range []string{"cpu", "io"} {
		for _, procs := range []int{1, 2, 4, 8} {
			for _, workers := range []int{1, 2, 4, 8} {
				b.Run(fmt.Sprintf("%s/P%d/W%d", workload, procs, workers), func(b *testing.B) {
					previous := runtime.GOMAXPROCS(procs)
					defer runtime.GOMAXPROCS(previous)
					clients := make([]bankclient.BankClient, 8)
					for i := range clients {
						clients[i] = experimentSource{name: fmt.Sprintf("Experiment-%d", i), io: workload == "io"}
					}
					aggregator := service.NewAggregator(clients, service.WithMaxConcurrentFetches(workers))
					ctx := context.Background()
					// RunParallel starts parallelism*GOMAXPROCS goroutines: always 8 here.
					b.SetParallelism(8 / procs)
					b.ReportAllocs()
					b.ResetTimer()
					b.RunParallel(func(pb *testing.PB) {
						for pb.Next() {
							result, err := aggregator.RefreshRates(ctx, "USD")
							if err != nil || len(result.Sources) != 8 {
								b.Errorf("aggregation failed: %v, sources=%d", err, len(result.Sources))
								return
							}
						}
					})
					b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "requests/s")
				})
			}
		}
	}
}

type experimentSource struct {
	name string
	io   bool
}

func (s experimentSource) Name() string { return s.name }

func (s experimentSource) FetchRate(ctx context.Context, currency string) (domain.CurrencyRate, error) {
	if err := ctx.Err(); err != nil {
		return domain.CurrencyRate{}, err
	}
	var digest [32]byte
	if s.io {
		timer := time.NewTimer(time.Millisecond)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return domain.CurrencyRate{}, ctx.Err()
		case <-timer.C:
		}
	} else {
		for i := 0; i < 512; i++ {
			digest = sha256.Sum256(digest[:])
		}
	}
	return domain.CurrencyRate{
		Currency: domain.CurrencyCode(currency), Bank: s.name,
		Buy: 90 + float64(digest[0])/100, Sell: 94,
		FetchedAt: time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC),
	}, nil
}
