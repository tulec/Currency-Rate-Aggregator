package main

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRunRequiresDatabaseURL(t *testing.T) {
	t.Setenv("DATABASE_URL", " ")
	require.ErrorContains(t, run(), "DATABASE_URL is required")
}

func TestRunRejectsEmptyBrokerBeforeOpeningDatabase(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://unused")
	t.Setenv("KAFKA_BROKERS", "localhost:9092, ")
	require.ErrorContains(t, run(), "empty broker")
}

func TestEnvOrDefaultTrimsValues(t *testing.T) {
	t.Setenv("KAFKA_TOPIC", " custom-rates ")
	require.Equal(t, "custom-rates", envOrDefault("KAFKA_TOPIC", "currency-rates"))
	t.Setenv("KAFKA_TOPIC", " ")
	require.Equal(t, "currency-rates", envOrDefault("KAFKA_TOPIC", "currency-rates"))
}

func TestRunRejectsDLQSameAsMainTopic(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://unused")
	t.Setenv("KAFKA_TOPIC", "rates")
	t.Setenv("KAFKA_DLQ_TOPIC", "rates")
	require.ErrorContains(t, run(), "must differ")
}
