package events_test

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"currency-rate-aggregator/internal/domain"
	"currency-rate-aggregator/internal/events"
	"currency-rate-aggregator/internal/storage"
	"github.com/segmentio/kafka-go"
	"github.com/stretchr/testify/require"
)

const (
	integrationEventCount = 60
	integrationTimeout    = 45 * time.Second
)

func TestKafkaPostgresEventIntegration(t *testing.T) {
	if os.Getenv("RUN_KAFKA_INTEGRATION") != "1" {
		t.Skip("set RUN_KAFKA_INTEGRATION=1 to run the Kafka/PostgreSQL integration test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	brokers := splitBrokers(envOrDefault("KAFKA_BROKERS", "localhost:9092"))
	databaseURL := envOrDefault("TEST_DATABASE_URL", "postgres://currency:currency@localhost:5433/currency_rates?sslmode=disable")
	store, closeStore, err := storage.OpenPostgresStore(ctx, databaseURL)
	require.NoError(t, err)
	require.NotNil(t, store)
	t.Cleanup(func() { require.NoError(t, closeStore()) })

	suffix := uniqueSuffix(t)
	topic := "integration-rates-" + suffix
	group := "integration-group-" + suffix
	bankPrefix := "it-" + suffix

	adminConn, err := createTopic(ctx, brokers, topic)
	require.NoError(t, err)
	t.Cleanup(func() {
		if adminConn != nil {
			require.NoError(t, adminConn.SetDeadline(time.Now().Add(10*time.Second)))
			require.NoError(t, adminConn.DeleteTopics(topic))
			require.NoError(t, adminConn.Close())
		}
	})

	cleanupDB, err := sql.Open("postgres", databaseURL)
	require.NoError(t, err)
	var idsMu sync.Mutex
	var eventIDs []string
	t.Cleanup(func() {
		idsMu.Lock()
		ids := append([]string(nil), eventIDs...)
		idsMu.Unlock()
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		_, cleanupErr := cleanupDB.ExecContext(cleanupCtx, `DELETE FROM rates WHERE bank LIKE $1`, bankPrefix+"%")
		require.NoError(t, cleanupErr)
		for _, id := range ids {
			_, cleanupErr = cleanupDB.ExecContext(cleanupCtx, `DELETE FROM processed_rate_events WHERE event_id = $1`, id)
			require.NoError(t, cleanupErr)
		}
		require.NoError(t, cleanupDB.Close())
	})

	first := &countingHandler{store: store, prefix: bankPrefix, ids: &eventIDs, idsMu: &idsMu}
	second := &countingHandler{store: store, prefix: bankPrefix, ids: &eventIDs, idsMu: &idsMu}
	consumer1 := events.NewConsumer(brokers, topic, group, first)
	consumer2 := events.NewConsumer(brokers, topic, group, second)
	consumerCtx, stopConsumers := context.WithCancel(ctx)
	consumerErrors := make(chan error, 2)
	go func() { consumerErrors <- consumer1.Run(consumerCtx) }()
	go func() { consumerErrors <- consumer2.Run(consumerCtx) }()
	t.Cleanup(func() {
		stopConsumers()
		require.NoError(t, consumer1.Close())
		require.NoError(t, consumer2.Close())
	})

	publisher := events.NewPublisher(brokers, topic)
	t.Cleanup(func() { require.NoError(t, publisher.Close()) })
	require.NoError(t, publisher.SaveRates(ctx, []domain.CurrencyRate{testRate(bankPrefix + "-publisher")}))
	require.NoError(t, publishPartitionedEvents(ctx, brokers, topic, bankPrefix))

	waitCtx, waitCancel := context.WithTimeout(ctx, integrationTimeout)
	defer waitCancel()
	deadline := time.Now().Add(integrationTimeout)
	var history []domain.CurrencyRate
	for {
		select {
		case consumerErr := <-consumerErrors:
			require.NoError(t, consumerErr, "consumer exited before integration assertions completed")
		default:
		}
		var historyErr error
		history, historyErr = store.History(waitCtx, "USD", integrationEventCount+20)
		if historyErr == nil && first.calls.Load() > 0 && second.calls.Load() > 0 &&
			countPrefix(history, bankPrefix+"-direct-") == integrationEventCount && countBank(history, bankPrefix+"-publisher") == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for Kafka deliveries: consumer calls=(%d,%d), history rows=%d, history error=%v", first.calls.Load(), second.calls.Load(), len(history), historyErr)
		}
		time.Sleep(100 * time.Millisecond)
	}
	require.Greater(t, first.calls.Load(), int64(0), "first group member should process messages")
	require.Greater(t, second.calls.Load(), int64(0), "second group member should process messages")

	verifyConcurrentDuplicate(t, ctx, store, bankPrefix, &eventIDs, &idsMu)
	verifyFailedTransactionRollback(t, ctx, store, bankPrefix, &eventIDs, &idsMu)
}

func publishPartitionedEvents(ctx context.Context, brokers []string, topic, bankPrefix string) error {
	writer := &kafka.Writer{
		Addr: kafka.TCP(brokers...), Topic: topic, Balancer: &kafka.Hash{},
		RequiredAcks: kafka.RequireAll, Async: false,
	}
	defer writer.Close()
	balancer := &kafka.Hash{}
	messages := make([]kafka.Message, 0, integrationEventCount)
	candidate := 0
	for partition := 0; partition < 2; partition++ {
		for i := 0; i < integrationEventCount/2; i++ {
			var id string
			for {
				id = fmt.Sprintf("%s-id-%d", bankPrefix, candidate)
				candidate++
				if got := balancer.Balance(kafka.Message{Key: []byte(id)}, 0, 1); got == partition {
					break
				}
			}
			rate := domain.CurrencyRate{
				Currency: "USD", Buy: 90 + float64(i)/100, Sell: 91 + float64(i)/100,
				Bank: fmt.Sprintf("%s-direct-%02d-%02d", bankPrefix, partition, i), FetchedAt: time.Now().UTC(),
			}
			value, err := json.Marshal(events.RateEvent{ID: id, Rates: []domain.CurrencyRate{rate}})
			if err != nil {
				return err
			}
			messages = append(messages, kafka.Message{Key: []byte(id), Value: value})
		}
	}
	return writer.WriteMessages(ctx, messages...)
}

type countingHandler struct {
	store  *storage.PostgresStore
	prefix string
	ids    *[]string
	idsMu  *sync.Mutex
	calls  atomic.Int64
}

func (h *countingHandler) SaveRateEvent(ctx context.Context, id string, rates []domain.CurrencyRate) error {
	h.calls.Add(1)
	h.idsMu.Lock()
	*h.ids = append(*h.ids, id)
	h.idsMu.Unlock()
	return h.store.SaveRateEvent(ctx, id, rates)
}

func verifyConcurrentDuplicate(t *testing.T, ctx context.Context, store *storage.PostgresStore, bankPrefix string, ids *[]string, idsMu *sync.Mutex) {
	t.Helper()
	eventID := "duplicate-" + strings.TrimPrefix(bankPrefix, "it-")
	bank := bankPrefix + "-duplicate"
	rate := testRate(bank)
	const workers = 16
	start := make(chan struct{})
	errs := make(chan error, workers)
	var workersDone sync.WaitGroup
	for i := 0; i < workers; i++ {
		workersDone.Add(1)
		go func() {
			defer workersDone.Done()
			<-start
			errs <- store.SaveRateEvent(ctx, eventID, []domain.CurrencyRate{rate})
		}()
	}
	close(start)
	workersDone.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	idsMu.Lock()
	*ids = append(*ids, eventID)
	idsMu.Unlock()
	history, err := store.History(ctx, "USD", 1000)
	require.NoError(t, err)
	require.Equal(t, 1, countBank(history, bank), "concurrent deliveries with one event ID must insert one history row")
}

func verifyFailedTransactionRollback(t *testing.T, ctx context.Context, store *storage.PostgresStore, bankPrefix string, ids *[]string, idsMu *sync.Mutex) {
	t.Helper()
	eventID := "rollback-" + strings.TrimPrefix(bankPrefix, "it-")
	validRate := testRate(bankPrefix + "-rollback")
	invalidRate := testRate(bankPrefix + "-invalid")
	invalidRate.Currency = "US!"
	err := store.SaveRateEvent(ctx, eventID, []domain.CurrencyRate{validRate, invalidRate})
	require.Error(t, err)
	// A successful retry with the same ID proves the marker was rolled back
	// together with the failed history transaction.
	require.NoError(t, store.SaveRateEvent(ctx, eventID, []domain.CurrencyRate{validRate}))
	idsMu.Lock()
	*ids = append(*ids, eventID)
	idsMu.Unlock()
	history, err := store.History(ctx, "USD", 1000)
	require.NoError(t, err)
	require.Equal(t, 1, countBank(history, validRate.Bank))
}

func testRate(bank string) domain.CurrencyRate {
	return domain.CurrencyRate{Currency: "USD", Buy: 90, Sell: 91, Bank: bank, FetchedAt: time.Now().UTC()}
}

func countPrefix(rates []domain.CurrencyRate, prefix string) int {
	count := 0
	for _, rate := range rates {
		if strings.HasPrefix(rate.Bank, prefix) {
			count++
		}
	}
	return count
}

func countBank(rates []domain.CurrencyRate, bank string) int {
	count := 0
	for _, rate := range rates {
		if rate.Bank == bank {
			count++
		}
	}
	return count
}

func createTopic(ctx context.Context, brokers []string, topic string) (*kafka.Conn, error) {
	if len(brokers) == 0 {
		return nil, fmt.Errorf("at least one Kafka broker is required")
	}
	brokerConn, err := kafka.DialContext(ctx, "tcp", brokers[0])
	if err != nil {
		return nil, err
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(30 * time.Second)
	}
	if err := brokerConn.SetDeadline(deadline); err != nil {
		_ = brokerConn.Close()
		return nil, err
	}
	controller, err := brokerConn.Controller()
	_ = brokerConn.Close()
	if err != nil {
		return nil, err
	}
	controllerConn, err := kafka.DialContext(ctx, "tcp", net.JoinHostPort(controller.Host, strconv.Itoa(controller.Port)))
	if err != nil {
		return nil, err
	}
	if err := controllerConn.SetDeadline(deadline); err != nil {
		_ = controllerConn.Close()
		return nil, err
	}
	if err := controllerConn.CreateTopics(kafka.TopicConfig{Topic: topic, NumPartitions: 2, ReplicationFactor: 1}); err != nil {
		_ = controllerConn.Close()
		return nil, err
	}
	// Creation acknowledgement precedes metadata propagation and leader election.
	waitCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	waitDeadline, _ := waitCtx.Deadline()
	if err := controllerConn.SetDeadline(waitDeadline); err != nil {
		_ = controllerConn.Close()
		return nil, err
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		partitions, readErr := controllerConn.ReadPartitions(topic)
		ready := readErr == nil && len(partitions) >= 2
		for _, partition := range partitions {
			if partition.Leader.ID < 0 || partition.Leader.Host == "" {
				ready = false
			}
		}
		if ready {
			if err := controllerConn.SetDeadline(deadline); err != nil {
				_ = controllerConn.Close()
				return nil, err
			}
			return controllerConn, nil
		}
		select {
		case <-waitCtx.Done():
			_ = controllerConn.Close()
			return nil, fmt.Errorf("wait for topic %s partition leaders: %w (last metadata error: %v)", topic, waitCtx.Err(), readErr)
		case <-ticker.C:
		}
	}
}

func splitBrokers(value string) []string {
	parts := strings.Split(value, ",")
	brokers := make([]string, 0, len(parts))
	for _, part := range parts {
		if broker := strings.TrimSpace(part); broker != "" {
			brokers = append(brokers, broker)
		}
	}
	return brokers
}

func envOrDefault(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}

func uniqueSuffix(t *testing.T) string {
	t.Helper()
	var bytes [8]byte
	_, err := rand.Read(bytes[:])
	require.NoError(t, err)
	return hex.EncodeToString(bytes[:])
}
