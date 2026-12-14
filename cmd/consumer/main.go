package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"currency-rate-aggregator/internal/events"
	"currency-rate-aggregator/internal/storage"
)

func main() {
	if err := run(); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func run() error {
	databaseURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if databaseURL == "" {
		return errors.New("DATABASE_URL is required for the rate history consumer")
	}
	brokers := strings.Split(envOrDefault("KAFKA_BROKERS", "localhost:9092"), ",")
	for i := range brokers {
		brokers[i] = strings.TrimSpace(brokers[i])
		if brokers[i] == "" {
			return errors.New("KAFKA_BROKERS contains an empty broker")
		}
	}
	topic := envOrDefault("KAFKA_TOPIC", "currency-rates")
	dlqTopic := envOrDefault("KAFKA_DLQ_TOPIC", topic+".dlq")
	if dlqTopic == topic {
		return errors.New("KAFKA_DLQ_TOPIC must differ from KAFKA_TOPIC")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	startupCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	store, closeStore, err := storage.OpenPostgresStore(startupCtx, databaseURL)
	cancel()
	if err != nil {
		return fmt.Errorf("open consumer storage: %w", err)
	}
	defer closeStore()
	consumer := events.NewConsumer(brokers, topic, envOrDefault("KAFKA_GROUP_ID", "currency-history"), store, events.WithDeadLetterTopic(dlqTopic))
	defer consumer.Close()
	err = consumer.Run(ctx)
	if errors.Is(err, context.Canceled) && ctx.Err() != nil {
		return nil
	}
	return err
}

func envOrDefault(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}
