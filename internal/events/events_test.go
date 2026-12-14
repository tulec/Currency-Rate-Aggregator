package events

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"

	"currency-rate-aggregator/internal/domain"
	"github.com/segmentio/kafka-go"
	"github.com/stretchr/testify/require"
)

func sampleRates() []domain.CurrencyRate {
	return []domain.CurrencyRate{{Currency: "USD", Buy: 90, Sell: 91, Bank: "Test Bank", FetchedAt: time.Now().UTC()}}
}

type writerStub struct {
	messages []kafka.Message
	err      error
	deadline bool
	closed   bool
	closeErr error
}

func (w *writerStub) WriteMessages(ctx context.Context, messages ...kafka.Message) error {
	_, w.deadline = ctx.Deadline()
	w.messages = append(w.messages, messages...)
	return w.err
}
func (w *writerStub) Close() error { w.closed = true; return w.closeErr }

func TestPublisherCloseReleasesOwnedTransportEvenOnWriterError(t *testing.T) {
	closeErr := errors.New("close failed")
	w := &writerStub{closeErr: closeErr}
	transportClosed := false
	p := &Publisher{writer: w, closeTransport: func() {
		require.True(t, w.closed, "flush and close writer before closing transport")
		transportClosed = true
	}}
	require.ErrorIs(t, p.Close(), closeErr)
	require.True(t, transportClosed)
}

func TestPublisherSerializesEventAndPropagatesFailure(t *testing.T) {
	w := &writerStub{}
	p := &Publisher{writer: w}
	require.NoError(t, p.SaveRates(context.Background(), sampleRates()))
	require.NoError(t, p.SaveRates(context.Background(), sampleRates()))
	require.Len(t, w.messages, 2)
	first, err := decode(w.messages[0].Value)
	require.NoError(t, err)
	second, err := decode(w.messages[1].Value)
	require.NoError(t, err)
	require.Len(t, first.ID, 32)
	require.NotEqual(t, first.ID, second.ID)
	require.Equal(t, first.ID, string(w.messages[0].Key))
	require.True(t, w.deadline)
	w.err = errors.New("broker unavailable")
	require.ErrorIs(t, p.SaveRates(context.Background(), sampleRates()), w.err)
	require.NoError(t, p.Close())
	require.True(t, w.closed)
}

func TestPublisherEmptyInvalidAndCanceledDoNotPublish(t *testing.T) {
	w := &writerStub{}
	p := &Publisher{writer: w}
	require.NoError(t, p.SaveRates(context.Background(), nil))
	require.Error(t, p.SaveRates(context.Background(), []domain.CurrencyRate{{Currency: "invalid"}}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, p.SaveRates(ctx, sampleRates()), context.Canceled)
	require.Empty(t, w.messages)
}

func TestKafkaConfigurationUsesSynchronousAcknowledgments(t *testing.T) {
	p := NewPublisher([]string{"localhost:9092"}, "rates")
	w := p.writer.(*kafka.Writer)
	require.Equal(t, kafka.RequireAll, w.RequiredAcks)
	require.False(t, w.Async)
	require.Equal(t, 1, w.BatchSize)
	require.Equal(t, 3, w.MaxAttempts)
	require.Equal(t, 100*time.Millisecond, w.WriteBackoffMin)
	require.Equal(t, time.Second, w.WriteBackoffMax)
	require.NotNil(t, p.closeTransport)
	require.Positive(t, w.WriteTimeout)
	require.NoError(t, p.Close())
	c := NewConsumer([]string{"localhost:9092"}, "rates", "history", &handlerStub{})
	r := c.reader.(*kafka.Reader)
	require.Zero(t, r.Config().CommitInterval)
	require.Equal(t, "history", r.Config().GroupID)
	require.NoError(t, c.Close())
}

type readerStub struct {
	messages  []kafka.Message
	fetches   int
	commits   []kafka.Message
	commitErr error
	order     *[]string
}

func (r *readerStub) FetchMessage(ctx context.Context) (kafka.Message, error) {
	r.fetches++
	if err := ctx.Err(); err != nil {
		return kafka.Message{}, err
	}
	if len(r.messages) == 0 {
		return kafka.Message{}, io.EOF
	}
	m := r.messages[0]
	r.messages = r.messages[1:]
	if r.order != nil {
		*r.order = append(*r.order, "fetch")
	}
	return m, nil
}
func (r *readerStub) CommitMessages(ctx context.Context, messages ...kafka.Message) error {
	if r.order != nil {
		*r.order = append(*r.order, "commit")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.commits = append(r.commits, messages...)
	return r.commitErr
}
func (r *readerStub) Close() error { return nil }

type handlerStub struct {
	ids    []string
	err    error
	order  *[]string
	cancel context.CancelFunc
}

func (h *handlerStub) SaveRateEvent(_ context.Context, id string, _ []domain.CurrencyRate) error {
	h.ids = append(h.ids, id)
	if h.order != nil {
		*h.order = append(*h.order, "save")
	}
	if h.cancel != nil {
		h.cancel()
	}
	return h.err
}

func eventMessage(t *testing.T, id string, offset int64) kafka.Message {
	t.Helper()
	value, err := json.Marshal(RateEvent{ID: id, Rates: sampleRates()})
	require.NoError(t, err)
	return kafka.Message{Value: value, Partition: 1, Offset: offset}
}

func TestConsumerSavesBeforeCommittingEachMessage(t *testing.T) {
	order := []string{}
	r := &readerStub{messages: []kafka.Message{eventMessage(t, "one", 1), eventMessage(t, "two", 2)}, order: &order}
	h := &handlerStub{order: &order}
	c := &Consumer{reader: r, handler: h}
	require.ErrorIs(t, c.Run(context.Background()), io.EOF)
	require.Equal(t, []string{"fetch", "save", "commit", "fetch", "save", "commit"}, order)
	require.Equal(t, []string{"one", "two"}, h.ids)
	require.Len(t, r.commits, 2)
}

func TestConsumerStopsAtFirstFailure(t *testing.T) {
	for _, mode := range []string{"save", "commit", "bad json", "invalid rates", "trailing json", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			r := &readerStub{messages: []kafka.Message{eventMessage(t, "one", 1), eventMessage(t, "two", 2)}}
			h := &handlerStub{}
			sentinel := errors.New("failure")
			switch mode {
			case "save":
				h.err = sentinel
			case "commit":
				r.commitErr = sentinel
			case "bad json":
				r.messages[0].Value = []byte("{")
			case "invalid rates":
				r.messages[0].Value = []byte(`{"id":"one","rates":[]}`)
			case "trailing json":
				r.messages[0].Value = append(r.messages[0].Value, []byte(` {}`)...)
			case "canceled":
				h.cancel = cancel
			}
			err := (&Consumer{reader: r, handler: h}).Run(ctx)
			require.Error(t, err)
			require.Equal(t, 1, r.fetches, "must not fetch a later offset after failure")
			if mode == "commit" {
				require.Len(t, r.commits, 1)
				require.ErrorIs(t, err, sentinel)
			} else {
				require.Empty(t, r.commits)
			}
			if mode == "save" {
				require.ErrorIs(t, err, sentinel)
			}
		})
	}
}

func TestConsumerAlreadyCanceledDoesNotFetch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := &readerStub{}
	require.ErrorIs(t, (&Consumer{reader: r, handler: &handlerStub{}}).Run(ctx), context.Canceled)
	require.Zero(t, r.fetches)
}
