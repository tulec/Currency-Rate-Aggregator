package events_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"currency-rate-aggregator/internal/domain"
	"currency-rate-aggregator/internal/events"
	"currency-rate-aggregator/internal/storage"
	"github.com/segmentio/kafka-go"
	"github.com/stretchr/testify/require"
)

func TestKafkaDeadLetterReplayIntegration(t *testing.T) {
	if os.Getenv("RUN_KAFKA_INTEGRATION") != "1" {
		t.Skip("set RUN_KAFKA_INTEGRATION=1 for live Kafka/PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	brokers := splitBrokers(envOrDefault("KAFKA_BROKERS", "localhost:9092"))
	databaseURL := envOrDefault("TEST_DATABASE_URL", "postgres://currency:currency@localhost:5433/currency_rates?sslmode=disable")
	store, closeStore, err := storage.OpenPostgresStore(ctx, databaseURL)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, closeStore()) })
	suffix := uniqueSuffix(t)
	topic, dlqTopic := "grade5-rates-"+suffix, "grade5-dlq-"+suffix
	for _, name := range []string{topic, dlqTopic} {
		admin, err := createTopic(ctx, brokers, name)
		require.NoError(t, err)
		t.Cleanup(func() {
			require.NoError(t, admin.SetDeadline(time.Now().Add(10*time.Second)))
			require.NoError(t, admin.DeleteTopics(name))
			require.NoError(t, admin.Close())
		})
	}
	db, err := sql.Open("postgres", databaseURL)
	require.NoError(t, err)
	failedID, healthyID := "replay-"+suffix, "healthy-"+suffix
	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		_, err := db.ExecContext(cleanupCtx, `DELETE FROM rates WHERE bank = $1 OR bank = $2`, failedID, healthyID)
		require.NoError(t, err)
		_, err = db.ExecContext(cleanupCtx, `DELETE FROM processed_rate_events WHERE event_id = $1 OR event_id = $2`, failedID, healthyID)
		require.NoError(t, err)
		require.NoError(t, db.Close())
	})
	handler := &recoveringHandler{store: store, failedID: failedID}
	consumer := events.NewConsumer(brokers, topic, "grade5-group-"+suffix, handler, events.WithDeadLetterTopic(dlqTopic))
	consumerCtx, stopConsumer := context.WithCancel(ctx)
	exit := make(chan error, 1)
	go func() { exit <- consumer.Run(consumerCtx) }()
	t.Cleanup(func() {
		stopConsumer()
		require.NoError(t, consumer.Close())
		select {
		case <-exit:
		case <-time.After(10 * time.Second):
			t.Error("consumer failed to stop")
		}
	})

	// All three records share one partition: later healthy work can only pass
	// the poison and failed transaction after both are durably quarantined.
	writer, err := kafka.DialLeader(ctx, "tcp", brokers[0], topic, 0)
	require.NoError(t, err)
	require.NoError(t, writer.SetWriteDeadline(time.Now().Add(15*time.Second)))
	failedValue, err := json.Marshal(events.RateEvent{ID: failedID, Rates: []domain.CurrencyRate{testRate(failedID)}})
	require.NoError(t, err)
	healthyValue, err := json.Marshal(events.RateEvent{ID: healthyID, Rates: []domain.CurrencyRate{testRate(healthyID)}})
	require.NoError(t, err)
	_, err = writer.WriteMessages(kafka.Message{Key: []byte("bad"), Value: []byte("{poison")}, kafka.Message{Key: []byte(failedID), Value: failedValue}, kafka.Message{Key: []byte(healthyID), Value: healthyValue})
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	require.Eventually(t, func() bool {
		var count int
		err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM rates WHERE bank = $1`, healthyID).Scan(&count)
		return err == nil && count == 1
	}, 30*time.Second, 100*time.Millisecond, "healthy message after poison must reach PostgreSQL")

	dlqReader := kafka.NewReader(kafka.ReaderConfig{Brokers: brokers, Topic: dlqTopic, GroupID: "grade5-inspect-" + suffix, StartOffset: kafka.FirstOffset, MaxWait: time.Second})
	defer dlqReader.Close()
	var replayLocation kafka.Message
	for range 2 {
		message, err := dlqReader.FetchMessage(ctx)
		require.NoError(t, err)
		record, err := events.DecodeDeadLetter(message.Value)
		require.NoError(t, err)
		require.Equal(t, topic, record.Topic)
		if string(record.Value) == string(failedValue) {
			replayLocation = message
		}
	}
	require.NotEmpty(t, replayLocation.Value, "failed transaction must be in DLQ")
	handler.recovered.Store(true)
	require.NoError(t, events.Replay(ctx, brokers, dlqTopic, replayLocation.Partition, replayLocation.Offset, nil))
	require.NoError(t, events.Replay(ctx, brokers, dlqTopic, replayLocation.Partition, replayLocation.Offset, nil))
	require.Eventually(t, func() bool { return handler.replayed.Load() >= 2 }, 30*time.Second, 100*time.Millisecond)
	var count int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM rates WHERE bank = $1`, failedID).Scan(&count))
	require.Equal(t, 1, count, "replaying the original event twice must have one business effect")
}

type recoveringHandler struct {
	store     *storage.PostgresStore
	failedID  string
	recovered atomic.Bool
	replayed  atomic.Int64
}

func (h *recoveringHandler) SaveRateEvent(ctx context.Context, id string, rates []domain.CurrencyRate) error {
	if id == h.failedID && !h.recovered.Load() {
		return errors.New("simulated temporary storage failure")
	}
	if err := h.store.SaveRateEvent(ctx, id, rates); err != nil {
		return err
	}
	if id == h.failedID {
		h.replayed.Add(1)
	}
	return nil
}
