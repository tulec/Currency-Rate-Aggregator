package config

import (
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

func loadProcessingConfig() (Config, error) {
	var cfg Config
	var err error
	if cfg.MaxConcurrentFetches, err = envInt("MAX_CONCURRENT_FETCHES", 4); err != nil {
		return cfg, err
	}
	if cfg.MaxInFlightRequests, err = envInt("MAX_INFLIGHT_REQUESTS", 32); err != nil {
		return cfg, err
	}
	if cfg.CircuitFailureThreshold, err = envInt("CIRCUIT_FAILURE_THRESHOLD", 3); err != nil {
		return cfg, err
	}
	if cfg.CircuitOpenTimeout, err = envDuration("CIRCUIT_OPEN_TIMEOUT", 30*time.Second); err != nil {
		return cfg, err
	}
	if cfg.RetryAttempts, err = envInt("RETRY_ATTEMPTS", 3); err != nil {
		return cfg, err
	}
	if cfg.RetryAttempts > 10 {
		return cfg, fmt.Errorf("RETRY_ATTEMPTS must not exceed 10")
	}
	if cfg.RetryBaseDelay, err = envDuration("RETRY_BASE_DELAY", 100*time.Millisecond); err != nil {
		return cfg, err
	}
	if cfg.RetryMaxDelay, err = envDuration("RETRY_MAX_DELAY", time.Second); err != nil {
		return cfg, err
	}
	if cfg.SourceTimeout, err = envDuration("SOURCE_TIMEOUT", 2*time.Second); err != nil {
		return cfg, err
	}
	if cfg.RetryBaseDelay > cfg.RetryMaxDelay {
		return cfg, fmt.Errorf("RETRY_BASE_DELAY must not exceed RETRY_MAX_DELAY")
	}
	cfg.KafkaTopic = envString("KAFKA_TOPIC", "currency-rates")
	if len(cfg.KafkaTopic) > 249 || cfg.KafkaTopic == "." || cfg.KafkaTopic == ".." {
		return cfg, fmt.Errorf("KAFKA_TOPIC must be a Kafka topic name")
	}
	for _, ch := range cfg.KafkaTopic {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_' || ch == '.') {
			return cfg, fmt.Errorf("KAFKA_TOPIC must contain only ASCII letters, digits, '.', '_' and '-'")
		}
	}
	if value := envString("KAFKA_BROKERS", ""); value != "" {
		for _, address := range strings.Split(value, ",") {
			address = strings.TrimSpace(address)
			host, port, splitErr := net.SplitHostPort(address)
			number, numberErr := strconv.Atoi(port)
			if splitErr != nil || host == "" || numberErr != nil || number < 1 || number > 65535 {
				return cfg, fmt.Errorf("KAFKA_BROKERS contains invalid host:port %q", address)
			}
			cfg.KafkaBrokers = append(cfg.KafkaBrokers, address)
		}
	}
	return cfg, nil
}
