package events

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"

	"currency-rate-aggregator/internal/domain"
	"github.com/segmentio/kafka-go"
	"github.com/stretchr/testify/require"
)

type orderedWriter struct {
	writerStub
	order *[]string
}

func (w *orderedWriter) WriteMessages(ctx context.Context, messages ...kafka.Message) error {
	*w.order = append(*w.order, "dlq")
	return w.writerStub.WriteMessages(ctx, messages...)
}

func TestConsumerQuarantinesBeforeCommitThenContinues(t *testing.T) {
	for _, failure := range []string{"malformed", "handler"} {
		t.Run(failure, func(t *testing.T) {
			order := []string{}
			poison := eventMessage(t, "failed", 7)
			poison.Topic = "rates"
			poison.Key = []byte{0, 255}
			poison.Headers = []kafka.Header{{Key: "binary", Value: []byte{255, 0}}}
			if failure == "malformed" {
				poison.Value = []byte{255, '{', 0}
			}
			r := &readerStub{messages: []kafka.Message{poison, eventMessage(t, "healthy", 8)}, order: &order}
			w := &orderedWriter{order: &order}
			h := &selectiveHandler{order: &order, failID: "failed"}
			c := &Consumer{reader: r, handler: h, topic: "rates", deadLetters: &Publisher{writer: w}}
			require.ErrorIs(t, c.Run(context.Background()), io.EOF)
			require.Len(t, r.commits, 2)
			require.Len(t, w.messages, 1)
			dlqIndex, commitIndex := -1, -1
			for i, step := range order {
				if step == "dlq" {
					dlqIndex = i
				}
				if step == "commit" && commitIndex < 0 {
					commitIndex = i
				}
			}
			require.Less(t, dlqIndex, commitIndex)
			record, err := DecodeDeadLetter(w.messages[0].Value)
			require.NoError(t, err)
			require.Equal(t, poison.Value, record.Value)
			require.Equal(t, poison.Key, record.Key)
			require.Equal(t, poison.Headers, record.Headers)
			require.Equal(t, int64(7), record.Offset)
			require.NotEmpty(t, record.Cause)
			require.False(t, record.FailedAt.IsZero())
			// Retried quarantine keeps its identity even though failure time differs.
			require.NoError(t, c.quarantine(context.Background(), poison, errors.New("again")))
			second, err := DecodeDeadLetter(w.messages[1].Value)
			require.NoError(t, err)
			require.Equal(t, record.ID, second.ID)
		})
	}
}

type selectiveHandler struct {
	order  *[]string
	failID string
}

func (h *selectiveHandler) SaveRateEvent(_ context.Context, id string, _ []domain.CurrencyRate) error {
	*h.order = append(*h.order, "save")
	if id == h.failID {
		return errors.New("database unavailable")
	}
	return nil
}

func TestConsumerDLQFailureAndCancellationDoNotCommit(t *testing.T) {
	for _, mode := range []string{"dlq failure", "parent canceled", "handler canceled"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			w := &writerStub{err: errors.New("dlq unavailable")}
			r := &readerStub{messages: []kafka.Message{eventMessage(t, "one", 1), eventMessage(t, "two", 2)}}
			h := &handlerStub{err: errors.New("save failed")}
			if mode == "parent canceled" {
				h.cancel = cancel
			}
			if mode == "handler canceled" {
				h.err = context.Canceled
			}
			c := &Consumer{reader: r, handler: h, deadLetters: &Publisher{writer: w}}
			require.Error(t, c.Run(ctx))
			require.Empty(t, r.commits)
			require.Equal(t, 1, r.fetches)
			if mode == "dlq failure" {
				require.Len(t, w.messages, 1)
			} else {
				require.Empty(t, w.messages)
			}
		})
	}
}

func TestReplayPreservesEventIDAndOriginalRecord(t *testing.T) {
	original := eventMessage(t, "stable-id", 3)
	record := DeadLetter{ID: "failure", Topic: "rates", Partition: 0, Offset: 3, Key: []byte("key"), Value: original.Value,
		Headers: []kafka.Header{{Key: "trace", Value: []byte("abc")}}}
	encoded, err := json.Marshal(record)
	require.NoError(t, err)
	record, err = DecodeDeadLetter(encoded)
	require.NoError(t, err)
	replayed, err := ReplayMessage(record, nil)
	require.NoError(t, err)
	require.Equal(t, record.Value, replayed.Value)
	require.Equal(t, record.Key, replayed.Key)
	require.Equal(t, record.Headers, replayed.Headers)
	require.Equal(t, "rates", replayed.Topic)
	correction := eventMessage(t, "different-id", 0).Value
	_, err = ReplayMessage(record, correction)
	require.ErrorContains(t, err, "preserve")
	corrected := eventMessage(t, "stable-id", 0).Value
	_, err = ReplayMessage(record, corrected)
	require.NoError(t, err)
	record.Value = []byte("{bad")
	_, err = ReplayMessage(record, nil)
	require.Error(t, err)
	_, err = ReplayMessage(record, corrected)
	require.NoError(t, err)
	_, err = DecodeDeadLetter([]byte(`{"topic":"rates"}`))
	require.Error(t, err)
}

func TestConsumerRejectsDLQLoopAndOwnsWriter(t *testing.T) {
	c := NewConsumer([]string{"localhost:9092"}, "rates", "group", &handlerStub{}, WithDeadLetterTopic("rates"))
	require.ErrorContains(t, c.Run(context.Background()), "differ")
	require.NoError(t, c.Close())
	w := &writerStub{}
	c = &Consumer{reader: &readerStub{}, deadLetters: &Publisher{writer: w}}
	require.NoError(t, c.Close())
	require.True(t, w.closed)
}
