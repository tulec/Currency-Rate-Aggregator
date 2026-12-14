package config

import (
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

func TestProcessingConfig(t *testing.T) {
	for _, key := range []string{"MAX_CONCURRENT_FETCHES", "MAX_INFLIGHT_REQUESTS", "CIRCUIT_FAILURE_THRESHOLD", "CIRCUIT_OPEN_TIMEOUT", "RETRY_ATTEMPTS", "RETRY_BASE_DELAY", "RETRY_MAX_DELAY", "SOURCE_TIMEOUT", "KAFKA_BROKERS", "KAFKA_TOPIC"} {
		t.Setenv(key, "")
	}
	cfg, err := Load()
	require.NoError(t, err)
	require.Equal(t, 4, cfg.MaxConcurrentFetches)
	require.Equal(t, 32, cfg.MaxInFlightRequests)
	require.Equal(t, 3, cfg.CircuitFailureThreshold)
	require.Equal(t, 30*time.Second, cfg.CircuitOpenTimeout)
	require.Equal(t, 3, cfg.RetryAttempts)
	require.Equal(t, 2*time.Second, cfg.SourceTimeout)
	require.Empty(t, cfg.KafkaBrokers)
	t.Setenv("MAX_CONCURRENT_FETCHES", "2")
	t.Setenv("KAFKA_BROKERS", " localhost:9092, broker:19092 ")
	cfg, err = Load()
	require.NoError(t, err)
	require.Equal(t, 2, cfg.MaxConcurrentFetches)
	require.Equal(t, []string{"localhost:9092", "broker:19092"}, cfg.KafkaBrokers)
}

func TestProcessingConfigRejectsInvalidValues(t *testing.T) {
	for _, tc := range []struct{ key, value string }{
		{"MAX_CONCURRENT_FETCHES", "0"}, {"RETRY_ATTEMPTS", "11"}, {"SOURCE_TIMEOUT", "-1s"},
		{"MAX_INFLIGHT_REQUESTS", "0"}, {"CIRCUIT_FAILURE_THRESHOLD", "0"}, {"CIRCUIT_OPEN_TIMEOUT", "0s"},
		{"RETRY_BASE_DELAY", "2s"}, {"KAFKA_BROKERS", "localhost"}, {"KAFKA_BROKERS", "localhost:99999"},
		{"KAFKA_BROKERS", "localhost:9092,"}, {"KAFKA_TOPIC", "bad topic"},
	} {
		t.Run(tc.key+tc.value, func(t *testing.T) {
			t.Setenv(tc.key, tc.value)
			_, err := Load()
			require.Error(t, err)
		})
	}
}
