package storage

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"currency-rate-aggregator/internal/domain"
	"github.com/stretchr/testify/require"
)

type eventResult struct {
	count int64
	err   error
}

func (r eventResult) LastInsertId() (int64, error) { return 0, nil }
func (r eventResult) RowsAffected() (int64, error) { return r.count, r.err }

type eventTx struct {
	execs       []fakeExec
	count       int64
	failAt      int
	err         error
	rowsErr     error
	commitErr   error
	rollbackErr error
	committed   bool
	rolledBack  bool
}

func (tx *eventTx) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	tx.execs = append(tx.execs, fakeExec{query: query, args: args})
	if tx.failAt == len(tx.execs) {
		return nil, tx.err
	}
	return eventResult{count: tx.count, err: tx.rowsErr}, nil
}
func (tx *eventTx) Commit() error   { tx.committed = tx.commitErr == nil; return tx.commitErr }
func (tx *eventTx) Rollback() error { tx.rolledBack = true; return tx.rollbackErr }

type eventDB struct {
	fakeDB
	eventTx *eventTx
}

func (d *eventDB) BeginTx(ctx context.Context, _ *sql.TxOptions) (txRunner, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d.beginErr != nil {
		return nil, d.beginErr
	}
	return d.eventTx, nil
}

func TestSaveRateEventCommitsMarkerAndHistoryTogether(t *testing.T) {
	tx := &eventTx{count: 1}
	s := &PostgresStore{db: &eventDB{eventTx: tx}}
	rates := []domain.CurrencyRate{{Currency: "usd", Buy: 90, Sell: 91, Bank: "Test", FetchedAt: time.Now()}}
	require.NoError(t, s.SaveRateEvent(context.Background(), "stable-id", rates))
	require.True(t, tx.committed)
	require.False(t, tx.rolledBack)
	require.Len(t, tx.execs, 2)
	require.Equal(t, postgresInsertRateEventSQL, tx.execs[0].query)
	require.Equal(t, []any{"stable-id"}, tx.execs[0].args)
	require.Equal(t, postgresInsertRateSQL, tx.execs[1].query)
	require.Equal(t, "USD", tx.execs[1].args[0])
}

func TestSaveRateEventDuplicateHasNoHistoryEffect(t *testing.T) {
	tx := &eventTx{count: 0}
	s := &PostgresStore{db: &eventDB{eventTx: tx}}
	require.NoError(t, s.SaveRateEvent(context.Background(), "duplicate", []domain.CurrencyRate{{Currency: "USD"}}))
	require.Len(t, tx.execs, 1)
	require.True(t, tx.committed)
}

func TestSaveRateEventRollsBackEveryFailure(t *testing.T) {
	sentinel := errors.New("transaction failure")
	for _, mode := range []string{"marker", "history", "result", "currency", "commit", "rollback"} {
		t.Run(mode, func(t *testing.T) {
			tx := &eventTx{count: 1, err: sentinel}
			rates := []domain.CurrencyRate{{Currency: "USD"}}
			switch mode {
			case "marker":
				tx.failAt = 1
			case "history":
				tx.failAt = 2
			case "result":
				tx.rowsErr = sentinel
			case "currency":
				rates[0].Currency = "invalid"
			case "commit":
				tx.commitErr = sentinel
			case "rollback":
				tx.failAt = 2
				tx.rollbackErr = errors.New("rollback failure")
			}
			err := (&PostgresStore{db: &eventDB{eventTx: tx}}).SaveRateEvent(context.Background(), "id", rates)
			require.Error(t, err)
			if mode != "currency" {
				require.ErrorIs(t, err, sentinel)
			}
			require.False(t, tx.committed)
			require.True(t, tx.rolledBack)
		})
	}
}

func TestSaveRateEventRejectsMissingInputAndCanceledContext(t *testing.T) {
	var nilStore *PostgresStore
	require.ErrorIs(t, nilStore.SaveRateEvent(context.Background(), "id", nil), ErrStoreNotConfigured)
	tx := &eventTx{}
	s := &PostgresStore{db: &eventDB{eventTx: tx}}
	require.Error(t, s.SaveRateEvent(context.Background(), "", []domain.CurrencyRate{{Currency: "USD"}}))
	require.Error(t, s.SaveRateEvent(context.Background(), "id", nil))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, s.SaveRateEvent(ctx, "id", []domain.CurrencyRate{{Currency: "USD"}}), context.Canceled)
	require.Empty(t, tx.execs)
}
