package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// Options configures the PostgreSQL adapter without importing internal/config.
type Options struct {
	MaxOpenConns     int
	MaxIdleConns     int
	ConnMaxIdle      time.Duration
	ReadConcurrency  int
	ConnectTimeout   time.Duration
	StatementTimeout time.Duration
	LockTimeout      time.Duration
	IdleInTxTimeout  time.Duration
	PeekTimeout      time.Duration
	TxTimeout        time.Duration
}

// Store owns all PostgreSQL connections, transaction boundaries, and SQL queries.
type Store struct {
	db      *sql.DB
	opts    Options
	readSem chan struct{}
}

// Open constructs a database/sql pool backed by pgx/v5/stdlib configured for
// Neon PgBouncer Transaction Pooler and Scale to Zero.
func Open(dsn string, opts Options) (*Store, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		// Never expose pgx.ParseConfig error text because it may contain DSN fragments.
		return nil, &Error{Op: "open", Kind: ErrorKindPrecondition}
	}

	// Force unnamed statement execution regardless of DSN query parameters.
	cfg.DefaultQueryExecMode = pgx.QueryExecModeExec
	cfg.StatementCacheCapacity = 0
	cfg.DescriptionCacheCapacity = 0
	if opts.ConnectTimeout > 0 {
		cfg.ConnectTimeout = opts.ConnectTimeout
	}

	db := stdlib.OpenDB(*cfg)
	db.SetMaxOpenConns(opts.MaxOpenConns)
	db.SetMaxIdleConns(opts.MaxIdleConns)
	db.SetConnMaxIdleTime(opts.ConnMaxIdle)

	readCap := max(opts.ReadConcurrency, 1)

	return &Store{
		db:      db,
		opts:    opts,
		readSem: make(chan struct{}, readCap),
	}, nil
}

// Close closes the underlying database/sql pool.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	if err := s.db.Close(); err != nil {
		return classifyError("close", err)
	}
	return nil
}

// Stats returns a snapshot of database/sql pool statistics for observability.
func (s *Store) Stats() sql.DBStats {
	if s == nil || s.db == nil {
		return sql.DBStats{}
	}
	return s.db.Stats()
}

// inTx runs fn inside a READ COMMITTED transaction with transaction-local
// statement, lock, and idle-in-transaction timeouts (PgBouncer safe), and
// sanitizes every returned error through classifyError.
func (s *Store) inTx(ctx context.Context, op string, fn func(ctx context.Context, tx *sql.Tx) error) error {
	txCtx, cancel := context.WithTimeout(ctx, s.opts.TxTimeout)
	defer cancel()
	return s.runTx(txCtx, op, &sql.TxOptions{Isolation: sql.LevelReadCommitted}, fn)
}

// inReadTx runs fn inside a REPEATABLE READ READ ONLY transaction so that
// several statements read one consistent snapshot. It holds a read slot, and
// the transaction timeout also bounds the wait for that slot.
func (s *Store) inReadTx(ctx context.Context, op string, fn func(ctx context.Context, tx *sql.Tx) error) error {
	txCtx, cancel := context.WithTimeout(ctx, s.opts.TxTimeout)
	defer cancel()
	err := s.withReadSlot(txCtx, func(slotCtx context.Context) error {
		return s.runTx(slotCtx, op, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}, fn)
	})
	return classifyError(op, err)
}

func (s *Store) runTx(txCtx context.Context, op string, txOpts *sql.TxOptions, fn func(ctx context.Context, tx *sql.Tx) error) error {
	tx, err := s.db.BeginTx(txCtx, txOpts)
	if err != nil {
		return classifyError(op, err)
	}
	defer func() { _ = tx.Rollback() }()

	const setTxTimeoutsSQL = `
SELECT set_config('statement_timeout', $1::text, true),
       set_config('lock_timeout', $2::text, true),
       set_config('idle_in_transaction_session_timeout', $3::text, true)`

	if _, err := tx.ExecContext(
		txCtx,
		setTxTimeoutsSQL,
		strconv.FormatInt(s.opts.StatementTimeout.Milliseconds(), 10),
		strconv.FormatInt(s.opts.LockTimeout.Milliseconds(), 10),
		strconv.FormatInt(s.opts.IdleInTxTimeout.Milliseconds(), 10),
	); err != nil {
		return classifyError(op, err)
	}

	if err := fn(txCtx, tx); err != nil {
		return classifyError(op, err)
	}

	if err := tx.Commit(); err != nil {
		return classifyError(op, err)
	}
	return nil
}

// withReadSlot limits concurrent read queries so /status and renderer bursts
// never starve the write engine out of DBMaxOpenConns.
func (s *Store) withReadSlot(ctx context.Context, fn func(ctx context.Context) error) error {
	select {
	case s.readSem <- struct{}{}:
		defer func() { <-s.readSem }()
		return fn(ctx)
	case <-ctx.Done():
		return fmt.Errorf("acquire read slot: %w", ctx.Err())
	}
}

// newCanonicalUUID generates a canonical UUIDv4 string shared by id and legacy_id.
func newCanonicalUUID() (string, error) {
	u, err := uuid.NewRandom()
	if err != nil {
		return "", errors.New("generate uuid failed")
	}
	return u.String(), nil
}
