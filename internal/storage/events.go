package storage

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"currency-rate-aggregator/internal/domain"
)

const postgresInsertRateEventSQL = `INSERT INTO processed_rate_events (event_id) VALUES ($1) ON CONFLICT (event_id) DO NOTHING`

// SaveRateEvent atomically records a delivery and its history. The unique event
// key also serializes concurrent duplicates in PostgreSQL.
func (s *PostgresStore) SaveRateEvent(ctx context.Context, eventID string, rates []domain.CurrencyRate) (err error) {
	if s == nil || s.db == nil {
		return ErrStoreNotConfigured
	}
	if strings.TrimSpace(eventID) == "" || len(eventID) > 128 {
		return errors.New("invalid rate event id")
	}
	if len(rates) == 0 {
		return errors.New("rate event must contain rates")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin rate event transaction: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			if rollbackErr := tx.Rollback(); rollbackErr != nil {
				err = errors.Join(err, fmt.Errorf("rollback rate event: %w", rollbackErr))
			}
		}
	}()
	result, err := tx.ExecContext(ctx, postgresInsertRateEventSQL, eventID)
	if err != nil {
		return fmt.Errorf("insert rate event marker: %w", err)
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read rate event marker result: %w", err)
	}
	if inserted > 0 {
		for _, rate := range rates {
			currency, err := domain.NormalizeCurrency(rate.Currency.String())
			if err != nil {
				return fmt.Errorf("normalize event rate currency: %w", err)
			}
			if _, err := tx.ExecContext(ctx, postgresInsertRateSQL, currency, rate.Buy, rate.Sell, rate.Bank, rate.FetchedAt.UTC()); err != nil {
				return fmt.Errorf("insert event rate history: %w", err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit rate event: %w", err)
	}
	committed = true
	return nil
}
