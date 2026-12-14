package events

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/segmentio/kafka-go"
)

// DeadLetter preserves the original Kafka record. JSON encodes byte fields as
// base64, including headers; replay can therefore restore the exact payload.
type DeadLetter struct {
	ID        string         `json:"id"`
	Topic     string         `json:"topic"`
	Partition int            `json:"partition"`
	Offset    int64          `json:"offset"`
	Key       []byte         `json:"key"`
	Value     []byte         `json:"value"`
	Headers   []kafka.Header `json:"headers"`
	Cause     string         `json:"cause"`
	FailedAt  time.Time      `json:"failed_at"`
}

func (c *Consumer) quarantine(ctx context.Context, message kafka.Message, cause error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	topic := message.Topic
	if topic == "" {
		topic = c.topic
	}
	id := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%d", topic, message.Partition, message.Offset)))
	record := DeadLetter{ID: hex.EncodeToString(id[:]), Topic: topic, Partition: message.Partition,
		Offset: message.Offset, Key: message.Key, Value: message.Value, Headers: message.Headers,
		Cause: cause.Error(), FailedAt: time.Now().UTC()}
	value, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("encode dead letter: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	if err := c.deadLetters.writer.WriteMessages(ctx, kafka.Message{Key: []byte(record.ID), Value: value}); err != nil {
		return fmt.Errorf("publish dead letter for %s/%d/%d: %w", topic, message.Partition, message.Offset, err)
	}
	return nil
}

func DecodeDeadLetter(value []byte) (DeadLetter, error) {
	var record DeadLetter
	if err := json.Unmarshal(value, &record); err != nil {
		return record, fmt.Errorf("decode dead letter: %w", err)
	}
	if record.ID == "" || record.Topic == "" || record.Partition < 0 || record.Offset < 0 {
		return record, errors.New("dead letter is missing source coordinates or payload")
	}
	return record, nil
}

// ReplayMessage validates a quarantined event and optional operator correction.
// A readable original ID must survive correction to retain database deduplication.
func ReplayMessage(record DeadLetter, corrected []byte) (kafka.Message, error) {
	value := record.Value
	if corrected != nil {
		value = corrected
	}
	event, err := decode(value)
	if err != nil {
		return kafka.Message{}, fmt.Errorf("invalid replay payload: %w", err)
	}
	var original struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(record.Value, &original) == nil && original.ID != "" && event.ID != original.ID {
		return kafka.Message{}, errors.New("corrected payload must preserve the original event id")
	}
	return kafka.Message{Topic: record.Topic, Key: record.Key, Value: value, Headers: record.Headers}, nil
}

// Replay reads exactly one explicitly selected DLQ record without joining or
// resetting any consumer group, then synchronously republishes it.
func Replay(ctx context.Context, brokers []string, dlqTopic string, partition int, offset int64, corrected []byte) error {
	if dlqTopic == "" || partition < 0 || offset < 0 {
		return errors.New("explicit DLQ topic, partition and nonnegative offset are required")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	reader := kafka.NewReader(kafka.ReaderConfig{Brokers: brokers, Topic: dlqTopic, Partition: partition,
		Dialer: &kafka.Dialer{Timeout: operationTimeout}, MaxWait: time.Second, MaxBytes: 10e6, QueueCapacity: 1})
	defer reader.Close()
	if err := reader.SetOffset(offset); err != nil {
		return fmt.Errorf("set DLQ offset: %w", err)
	}
	message, err := reader.FetchMessage(ctx)
	if err != nil {
		return fmt.Errorf("read DLQ record: %w", err)
	}
	if message.Offset != offset {
		return fmt.Errorf("requested DLQ offset %d is unavailable; got %d", offset, message.Offset)
	}
	record, err := DecodeDeadLetter(message.Value)
	if err != nil {
		return err
	}
	if record.Topic == dlqTopic {
		return errors.New("replay destination must differ from DLQ topic")
	}
	replay, err := ReplayMessage(record, corrected)
	if err != nil {
		return err
	}
	publisher := NewPublisher(brokers, record.Topic)
	defer publisher.Close()
	replay.Topic = "" // Writer has a fixed destination topic.
	if err := publisher.writer.WriteMessages(ctx, replay); err != nil {
		return fmt.Errorf("publish replay: %w", err)
	}
	return nil
}
