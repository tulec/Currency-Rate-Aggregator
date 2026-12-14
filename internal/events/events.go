// Package events transports rate history updates through Kafka.
package events

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"currency-rate-aggregator/internal/domain"
	"github.com/segmentio/kafka-go"
)

const operationTimeout = 10 * time.Second

type RateEvent struct {
	ID    string                `json:"id"`
	Rates []domain.CurrencyRate `json:"rates"`
}

type messageWriter interface {
	WriteMessages(context.Context, ...kafka.Message) error
	Close() error
}

type Publisher struct {
	writer         messageWriter
	closeTransport func()
}

func NewPublisher(brokers []string, topic string) *Publisher {
	transport := &kafka.Transport{DialTimeout: operationTimeout}
	return &Publisher{writer: &kafka.Writer{
		Addr: kafka.TCP(brokers...), Topic: topic, Balancer: &kafka.Hash{},
		RequiredAcks: kafka.RequireAll, Async: false,
		BatchSize: 1, MaxAttempts: 3,
		WriteBackoffMin: 100 * time.Millisecond, WriteBackoffMax: time.Second,
		ReadTimeout: operationTimeout, WriteTimeout: operationTimeout,
		Transport: transport,
	}, closeTransport: transport.CloseIdleConnections}
}

func (p *Publisher) SaveRates(ctx context.Context, rates []domain.CurrencyRate) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(rates) == 0 {
		return nil
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return fmt.Errorf("generate rate event id: %w", err)
	}
	event := RateEvent{ID: hex.EncodeToString(id[:]), Rates: rates}
	if err := validate(event); err != nil {
		return err
	}
	value, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("encode rate event: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	// One immutable message is retried internally by kafka-go, preserving its ID.
	if err := p.writer.WriteMessages(ctx, kafka.Message{Key: []byte(event.ID), Value: value}); err != nil {
		return fmt.Errorf("publish rate event %s: %w", event.ID, err)
	}
	return nil
}

func (p *Publisher) Close() error {
	err := p.writer.Close()
	// Writer.Close only closes transports created by kafka.NewWriter; this
	// publisher owns the explicitly configured transport above.
	if p.closeTransport != nil {
		p.closeTransport()
	}
	return err
}

type RateEventHandler interface {
	SaveRateEvent(context.Context, string, []domain.CurrencyRate) error
}

type messageReader interface {
	FetchMessage(context.Context) (kafka.Message, error)
	CommitMessages(context.Context, ...kafka.Message) error
	Close() error
}

type Consumer struct {
	reader          messageReader
	handler         RateEventHandler
	topic           string
	deadLetterTopic string
	deadLetters     *Publisher
}

type ConsumerOption func(*Consumer)

// WithDeadLetterTopic enables durable quarantine before acknowledging failures.
func WithDeadLetterTopic(topic string) ConsumerOption {
	return func(c *Consumer) { c.deadLetterTopic = topic }
}

func NewConsumer(brokers []string, topic, group string, handler RateEventHandler, options ...ConsumerOption) *Consumer {
	c := &Consumer{reader: kafka.NewReader(kafka.ReaderConfig{
		Brokers: brokers, Topic: topic, GroupID: group,
		CommitInterval: 0, StartOffset: kafka.FirstOffset,
		Dialer:  &kafka.Dialer{Timeout: operationTimeout},
		MaxWait: time.Second, MaxBytes: 10e6, QueueCapacity: 32,
	}), handler: handler, topic: topic}
	for _, option := range options {
		option(c)
	}
	if c.deadLetterTopic != "" && c.deadLetterTopic != topic {
		c.deadLetters = NewPublisher(brokers, c.deadLetterTopic)
	}
	return c
}

// Run processes one message at a time. Failed events are acknowledged only
// after durable quarantine when enabled; otherwise any failure stops the loop.
func (c *Consumer) Run(ctx context.Context) error {
	if c.handler == nil {
		return errors.New("rate event handler is required")
	}
	if c.deadLetterTopic != "" && c.deadLetterTopic == c.topic {
		return errors.New("dead letter topic must differ from source topic")
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		message, err := c.reader.FetchMessage(ctx)
		if err != nil {
			return fmt.Errorf("fetch rate event: %w", err)
		}
		event, err := decode(message.Value)
		if err == nil {
			processCtx, cancel := context.WithTimeout(ctx, operationTimeout)
			err = c.handler.SaveRateEvent(processCtx, event.ID, event.Rates)
			cancel()
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, context.Canceled) {
				return err
			}
			if c.deadLetters == nil {
				return fmt.Errorf("process rate event at partition %d offset %d: %w", message.Partition, message.Offset, err)
			}
			if dlqErr := c.quarantine(ctx, message, err); dlqErr != nil {
				return dlqErr
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		commitCtx, cancel := context.WithTimeout(ctx, operationTimeout)
		err = c.reader.CommitMessages(commitCtx, message)
		cancel()
		if err != nil {
			return fmt.Errorf("commit rate event %s: %w", event.ID, err)
		}
	}
}

func (c *Consumer) Close() error {
	err := c.reader.Close()
	if c.deadLetters != nil {
		err = errors.Join(err, c.deadLetters.Close())
	}
	return err
}

func decode(value []byte) (RateEvent, error) {
	var event RateEvent
	decoder := json.NewDecoder(bytes.NewReader(value))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&event); err != nil {
		return event, err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return event, errors.New("unexpected trailing event data")
	}
	return event, validate(event)
}

func validate(event RateEvent) error {
	if strings.TrimSpace(event.ID) == "" || len(event.ID) > 128 {
		return errors.New("event id must contain 1 to 128 characters")
	}
	if len(event.Rates) == 0 {
		return errors.New("event rates must not be empty")
	}
	for _, rate := range event.Rates {
		if _, err := domain.NormalizeCurrency(rate.Currency.String()); err != nil {
			return fmt.Errorf("invalid rate currency: %w", err)
		}
		if strings.TrimSpace(rate.Bank) == "" || rate.FetchedAt.IsZero() {
			return errors.New("rate bank and fetched_at are required")
		}
		if rate.Buy <= 0 || rate.Sell <= 0 || math.IsNaN(rate.Buy) || math.IsNaN(rate.Sell) || math.IsInf(rate.Buy, 0) || math.IsInf(rate.Sell, 0) {
			return errors.New("rate buy and sell must be finite positive numbers")
		}
	}
	return nil
}
