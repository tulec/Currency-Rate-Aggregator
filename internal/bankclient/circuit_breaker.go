package bankclient

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"currency-rate-aggregator/internal/domain"
)

// ErrCircuitOpen is returned when the breaker is open or a half-open probe is
// already in progress. It also matches domain.ErrBankUnavailable.
var ErrCircuitOpen = errors.New("circuit breaker open")

// CircuitBreakerPolicy controls when the breaker opens and how long it stays
// open before allowing one probe. Zero values use conservative defaults.
type CircuitBreakerPolicy struct {
	FailureThreshold int
	OpenTimeout      time.Duration
}

const (
	defaultCircuitFailureThreshold = 3
	defaultCircuitOpenTimeout      = 30 * time.Second
)

type circuitState uint8

const (
	circuitClosed circuitState = iota
	circuitOpen
	circuitHalfOpen
)

// CircuitBreaker wraps a BankClient and temporarily rejects calls after
// consecutive temporary source failures.
type CircuitBreaker struct {
	client        BankClient
	policy        CircuitBreakerPolicy
	mu            sync.Mutex
	state         circuitState
	failures      int
	openedAt      time.Time
	probeInFlight bool
	generation    uint64
	now           func() time.Time
}

// NewCircuitBreaker wraps client with a concurrency-safe circuit breaker.
func NewCircuitBreaker(client BankClient, policy CircuitBreakerPolicy) *CircuitBreaker {
	if policy.FailureThreshold <= 0 {
		policy.FailureThreshold = defaultCircuitFailureThreshold
	}
	if policy.OpenTimeout <= 0 {
		policy.OpenTimeout = defaultCircuitOpenTimeout
	}
	return &CircuitBreaker{client: client, policy: policy, now: time.Now}
}

func (c *CircuitBreaker) Name() string {
	if c == nil || c.client == nil {
		return unknownBankName
	}
	return c.client.Name()
}

func (c *CircuitBreaker) FetchRate(ctx context.Context, currency string) (domain.CurrencyRate, error) {
	if err := ctx.Err(); err != nil {
		return domain.CurrencyRate{}, err
	}
	if c == nil || c.client == nil {
		return domain.CurrencyRate{}, domain.ErrBankUnavailable
	}

	generation, probe, err := c.reserve()
	if err != nil {
		return domain.CurrencyRate{}, err
	}

	rate, callErr := c.client.FetchRate(ctx, currency)
	canceled := ctx.Err()
	c.complete(generation, probe, callErr, canceled != nil)
	if canceled != nil {
		return domain.CurrencyRate{}, canceled
	}
	return rate, callErr
}

func (c *CircuitBreaker) reserve() (generation uint64, probe bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.state == circuitOpen {
		if c.now().Sub(c.openedAt) < c.policy.OpenTimeout {
			return 0, false, circuitOpenError()
		}
		c.state = circuitHalfOpen
		c.generation++
		c.probeInFlight = true
		return c.generation, true, nil
	}
	if c.state == circuitHalfOpen {
		if c.probeInFlight {
			return 0, false, circuitOpenError()
		}
		c.probeInFlight = true
		return c.generation, true, nil
	}
	return c.generation, false, nil
}

func (c *CircuitBreaker) complete(generation uint64, probe bool, callErr error, canceled bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if generation != c.generation {
		return
	}

	if probe {
		if c.state != circuitHalfOpen || !c.probeInFlight {
			return
		}
		c.probeInFlight = false
		switch {
		case canceled:
			// Keep the breaker open for another cooldown after an abandoned probe.
			c.state = circuitOpen
			c.openedAt = c.now()
			c.generation++
		case callErr == nil:
			c.state = circuitClosed
			c.failures = 0
			c.generation++
		case isTemporaryBankError(callErr):
			c.state = circuitOpen
			c.openedAt = c.now()
			c.failures = c.policy.FailureThreshold
			c.generation++
		default:
			// A permanent response proves the source answered, so allow normal
			// closed-state calls to proceed and begin a fresh failure streak.
			c.state = circuitClosed
			c.failures = 0
			c.generation++
		}
		return
	}

	if c.state != circuitClosed || canceled {
		return
	}
	if callErr == nil || !isTemporaryBankError(callErr) {
		c.failures = 0
		return
	}
	c.failures++
	if c.failures >= c.policy.FailureThreshold {
		c.state = circuitOpen
		c.openedAt = c.now()
		c.probeInFlight = false
		c.generation++
	}
}

func circuitOpenError() error {
	return fmt.Errorf("%w: %w", ErrCircuitOpen, domain.ErrBankUnavailable)
}
