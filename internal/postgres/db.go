package postgres

import (
	"context"
	"database/sql"
	"errors"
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

// errRollbackTx aborts a write transaction cleanly without reporting an error
// when a business outcome skips or rejects after inserting a lock row.
var errRollbackTx = errors.New("rollback transaction without error")

// inTx runs fn inside a READ COMMITTED transaction with transaction-local
// statement, lock, and idle-in-transaction timeouts (PgBouncer safe), and
// sanitizes every returned error through classifyError.
func (s *Store) inTx(ctx context.Context, op string, fn func(ctx context.Context, tx *sql.Tx) error) error {
	txCtx, cancel := context.WithTimeout(ctx, s.opts.TxTimeout)
	defer cancel()
	return classifyError(op, s.runTx(txCtx, &sql.TxOptions{Isolation: sql.LevelReadCommitted}, fn))
}

// inReadTx runs fn inside a REPEATABLE READ READ ONLY transaction so that
// several statements read one consistent snapshot. It holds a read slot, and
// the transaction timeout also bounds the wait for that slot.
func (s *Store) inReadTx(ctx context.Context, op string, fn func(ctx context.Context, tx *sql.Tx) error) error {
	return s.withReadSlot(ctx, op, func(readCtx context.Context) error {
		return s.runTx(readCtx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}, fn)
	})
}

func (s *Store) runTx(txCtx context.Context, txOpts *sql.TxOptions, fn func(ctx context.Context, tx *sql.Tx) error) error {
	tx, err := s.db.BeginTx(txCtx, txOpts)
	if err != nil {
		return err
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
		return err
	}

	if err := fn(txCtx, tx); err != nil {
		if errors.Is(err, errRollbackTx) {
			return tx.Rollback()
		}
		return err
	}
	return tx.Commit()
}

// withReadSlot limits concurrent read queries so /status and renderer bursts
// never starve the write engine out of DBMaxOpenConns. The same timeout
// covers both waiting for a slot and executing the read.
func (s *Store) withReadSlot(ctx context.Context, op string, fn func(ctx context.Context) error) error {
	readCtx, cancel := context.WithTimeout(ctx, s.opts.TxTimeout)
	defer cancel()
	select {
	case s.readSem <- struct{}{}:
		defer func() { <-s.readSem }()
		return classifyError(op, fn(readCtx))
	case <-readCtx.Done():
		return classifyError(op, readCtx.Err())
	}
}

// execRowsAffected runs a write statement and reports how many rows it changed.
func execRowsAffected(ctx context.Context, tx *sql.Tx, query string, args ...any) (int, error) {
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

// newCanonicalUUID generates a canonical UUIDv4 string shared by id and legacy_id.
func newCanonicalUUID() (string, error) {
	u, err := uuid.NewRandom()
	if err != nil {
		return "", errors.New("generate uuid failed")
	}
	return u.String(), nil
}
