package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"currency-rate-aggregator/internal/bankclient"
	"currency-rate-aggregator/internal/cache"
	"currency-rate-aggregator/internal/config"
	"currency-rate-aggregator/internal/domain"
	"currency-rate-aggregator/internal/events"
	"currency-rate-aggregator/internal/httpapi"
	appmetrics "currency-rate-aggregator/internal/metrics"
	"currency-rate-aggregator/internal/ratelimit"
	"currency-rate-aggregator/internal/service"
	"currency-rate-aggregator/internal/storage"
)

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	if err := run(logger); err != nil {
		logger.Error("application failed", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		logger.Error("load config", slog.String("error", err.Error()))
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	requestCtx, cancelRequests := context.WithCancel(context.Background())
	defer cancelRequests()

	startupCtx, cancelStartup := context.WithTimeout(ctx, cfg.ShutdownTimeout)
	store, closeStore, err := storage.OpenPostgresStore(startupCtx, cfg.DatabaseURL)
	cancelStartup()
	if err != nil {
		logger.Error("setup postgres store", slog.String("error", err.Error()))
		return err
	}
	defer func() {
		if err := closeStore(); err != nil {
			logger.Error("close postgres store", slog.String("error", err.Error()))
		}
	}()

	clients, err := bankclient.NewClients(cfg.RateSources, bankclient.SourceOptions{
		CBRDailyURL:        cfg.CBRDailyURL,
		FrankfurterBaseURL: cfg.FrankfurterBaseURL,
		TBankRatesURL:      cfg.TBankRatesURL,
		TBankRateCategory:  cfg.TBankRateCategory,
	})
	if err != nil {
		logger.Error("setup rate sources", slog.String("error", err.Error()))
		return err
	}
	for i, client := range clients {
		retrying := bankclient.NewRetryClient(client, bankclient.RetryPolicy{
			Attempts: cfg.RetryAttempts, BaseDelay: cfg.RetryBaseDelay,
			MaxDelay: cfg.RetryMaxDelay, AttemptTimeout: cfg.SourceTimeout,
		})
		clients[i] = bankclient.NewCircuitBreaker(retrying, bankclient.CircuitBreakerPolicy{
			FailureThreshold: cfg.CircuitFailureThreshold, OpenTimeout: cfg.CircuitOpenTimeout,
		})
	}
	var historyWriter interface {
		SaveRates(context.Context, []domain.CurrencyRate) error
	}
	if store != nil {
		historyWriter = store
	}
	if len(cfg.KafkaBrokers) > 0 {
		publisher := events.NewPublisher(cfg.KafkaBrokers, cfg.KafkaTopic)
		defer func() {
			if err := publisher.Close(); err != nil {
				logger.Error("close Kafka publisher", "error", err)
			}
		}()
		historyWriter = publisher
		logger.Info("Kafka history enabled", "topic", cfg.KafkaTopic)
	}
	rateCache := cache.NewTTLCache(cfg.CacheTTL)
	metrics := appmetrics.NewHTTPMetrics()
	aggregator := service.NewAggregatorWithCacheAndStore(clients, rateCache, historyWriter,
		service.WithMaxConcurrentFetches(cfg.MaxConcurrentFetches), service.WithMaxInFlightRequests(cfg.MaxInFlightRequests)).
		WithMetrics(metrics).
		WithLogger(logger)

	scheduler, err := service.NewScheduler(aggregator, cfg.SchedulerCurrencies, cfg.SchedulerInterval, logger)
	if err != nil {
		logger.Error("setup scheduler", slog.String("error", err.Error()))
		return err
	}
	limiter := ratelimit.New(cfg.RateLimitRPM)

	server := &http.Server{
		BaseContext:  func(net.Listener) context.Context { return requestCtx },
		Addr:         cfg.HTTPAddr,
		Handler:      httpapi.NewRouterWithHistoryRateLimitAndMetrics(aggregator, store, logger, limiter, metrics),
		ReadTimeout:  cfg.ReadTimeout,
		WriteTimeout: cfg.WriteTimeout,
	}

	schedulerDone := make(chan struct{})
	go func() {
		defer close(schedulerDone)
		logger.Info("scheduler started",
			slog.Duration("interval", cfg.SchedulerInterval),
			slog.Any("currencies", cfg.SchedulerCurrencies),
		)
		scheduler.Run(ctx)
	}()

	serverErrors := make(chan error, 1)
	go func() {
		logger.Info("server started", slog.String("addr", cfg.HTTPAddr))
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("server failed", slog.String("error", err.Error()))
			serverErrors <- err
			stop()
		}
	}()

	<-ctx.Done()
	stop()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()

	logger.Info("server stopping", slog.Duration("timeout", cfg.ShutdownTimeout))
	if err := server.Shutdown(shutdownCtx); err != nil {
		cancelRequests()
		logger.Error("graceful shutdown failed", slog.String("error", err.Error()))
		if closeErr := server.Close(); closeErr != nil {
			logger.Error("server close failed", slog.String("error", closeErr.Error()))
		}
	}

	select {
	case <-schedulerDone:
	case <-shutdownCtx.Done():
		logger.Error("scheduler shutdown timed out", slog.String("error", shutdownCtx.Err().Error()))
	}

	logger.Info("server stopped")
	select {
	case err := <-serverErrors:
		return err
	default:
		return nil
	}
}
