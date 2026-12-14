package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"currency-rate-aggregator/internal/events"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func run(args []string) error {
	flags := flag.NewFlagSet("replay", flag.ContinueOnError)
	mainTopic := envOrDefault("KAFKA_TOPIC", "currency-rates")
	topic := flags.String("topic", envOrDefault("KAFKA_DLQ_TOPIC", mainTopic+".dlq"), "DLQ topic")
	partition := flags.Int("partition", -1, "explicit DLQ partition")
	offset := flags.Int64("offset", -1, "explicit DLQ offset")
	payload := flags.String("payload", "", "optional corrected RateEvent JSON file (preserve original id)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *partition < 0 || *offset < 0 {
		return fmt.Errorf("usage: replay -partition N -offset N [-topic DLQ] [-payload corrected.json]")
	}
	brokers := strings.Split(envOrDefault("KAFKA_BROKERS", "localhost:9092"), ",")
	for i := range brokers {
		brokers[i] = strings.TrimSpace(brokers[i])
		if brokers[i] == "" {
			return fmt.Errorf("KAFKA_BROKERS contains an empty broker")
		}
	}
	var corrected []byte
	if *payload != "" {
		var err error
		corrected, err = os.ReadFile(*payload)
		if err != nil {
			return fmt.Errorf("read corrected payload: %w", err)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := events.Replay(ctx, brokers, *topic, *partition, *offset, corrected); err != nil {
		return err
	}
	log.Printf("replayed DLQ %s partition %d offset %d", *topic, *partition, *offset)
	return nil
}

func envOrDefault(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}
