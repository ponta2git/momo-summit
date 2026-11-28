package config

import (
	"errors"
	"time"
)

// FlyKillTimeout is the Fly.io Machine kill_timeout defined in fly.toml.
const FlyKillTimeout = 30 * time.Second

// Tuning centralizes performance, pool, timeout, and shutdown parameters.
// All invariants across interacting budgets are checked by Validate.
type Tuning struct {
	MemoryLimitBytes int64

	DBMaxOpenConns       int
	DBMaxIdleConns       int
	DBConnMaxIdle        time.Duration
	DBReadConcurrency    int
	DBConnectTimeout     time.Duration
	DBStatementTimeout   time.Duration
	DBLockTimeout        time.Duration
	DBIdleInTxTimeout    time.Duration
	DBPeekTimeout        time.Duration
	DBTxTimeout          time.Duration
	StartupRetryInitial  time.Duration
	StartupRetryMax      time.Duration
	LoopBackoffInitial   time.Duration
	LoopBackoffMax       time.Duration
	OutboxBackoffInitial time.Duration
	OutboxBackoffMax     time.Duration
	RendererMaxRetrySpan time.Duration
	MaxSleep             time.Duration
	PurgeBatchLimit      int

	DiscordAckTimeout      time.Duration
	DiscordSendTimeout     time.Duration
	IdentifyMinInterval    time.Duration
	IdentifyMaxPer24h      int
	SessionStartMinRemain  int
	CommandQueueCap        int
	CommandEnqueueDeadline time.Duration
	InteractionWaitTimeout time.Duration

	ShutdownGrace        time.Duration
	ShutdownCancelWait   time.Duration
	ShutdownGatewayClose time.Duration
	ShutdownDBClose      time.Duration
}

// DefaultTuning returns the tuned baseline for Fly.io shared-cpu-1x / 256 MB RAM
// with Neon Transaction Pooler + Scale to Zero.
func DefaultTuning() Tuning {
	return Tuning{
		MemoryLimitBytes: 192 << 20, // 192 MiB soft fallback when GOMEMLIMIT is unset

		DBMaxOpenConns:       4,
		DBMaxIdleConns:       2,
		DBConnMaxIdle:        30 * time.Second,
		DBReadConcurrency:    2,
		DBConnectTimeout:     5 * time.Second,
		DBStatementTimeout:   4 * time.Second,
		DBLockTimeout:        3 * time.Second,
		DBIdleInTxTimeout:    10 * time.Second,
		DBPeekTimeout:        2 * time.Second,
		DBTxTimeout:          10 * time.Second,
		StartupRetryInitial:  1 * time.Second,
		StartupRetryMax:      60 * time.Second,
		LoopBackoffInitial:   1 * time.Second,
		LoopBackoffMax:       5 * time.Minute,
		OutboxBackoffInitial: 5 * time.Second,
		OutboxBackoffMax:     5 * time.Minute,
		RendererMaxRetrySpan: 10 * time.Minute,
		MaxSleep:             10 * time.Minute,
		PurgeBatchLimit:      100,

		DiscordAckTimeout:      2 * time.Second,
		DiscordSendTimeout:     5 * time.Second,
		IdentifyMinInterval:    120 * time.Second,
		IdentifyMaxPer24h:      500,
		SessionStartMinRemain:  5,
		CommandQueueCap:        16,
		CommandEnqueueDeadline: 18 * time.Second,
		InteractionWaitTimeout: 28 * time.Second,

		ShutdownGrace:        18 * time.Second,
		ShutdownCancelWait:   3 * time.Second,
		ShutdownGatewayClose: 3 * time.Second,
		ShutdownDBClose:      3 * time.Second,
	}
}

// Validate verifies all resource and timeout inequalities.
func (t Tuning) Validate() error {
	switch {
	case t.MemoryLimitBytes <= 0:
		return errors.New("memory limit must be positive")
	case t.DBMaxOpenConns < 2:
		return errors.New("db max open conns must be at least 2")
	case t.DBMaxIdleConns < 0 || t.DBMaxIdleConns > t.DBMaxOpenConns:
		return errors.New("db max idle conns out of range")
	case t.DBConnMaxIdle <= 0:
		return errors.New("db conn max idle must be positive to release idle Neon connections")
	case t.DBReadConcurrency < 1 || t.DBReadConcurrency >= t.DBMaxOpenConns:
		return errors.New("db read concurrency must leave capacity for the write engine")
	case t.DBConnectTimeout <= 0 || t.DBStatementTimeout <= 0 || t.DBLockTimeout <= 0 || t.DBIdleInTxTimeout <= 0:
		return errors.New("db timeouts must be positive")
	case t.DBPeekTimeout <= 0 || t.DBTxTimeout <= 0:
		return errors.New("db peek and tx timeouts must be positive")
	case t.DBConnectTimeout+t.DBStatementTimeout > t.DBTxTimeout:
		return errors.New("db tx timeout must cover connect + statement timeout")
	case t.DBLockTimeout > t.DBStatementTimeout:
		return errors.New("db lock timeout must not exceed statement timeout")
	case t.DiscordAckTimeout <= 0 || t.DiscordAckTimeout >= 3*time.Second:
		return errors.New("discord ack timeout must be strictly under 3 seconds")
	case t.DiscordSendTimeout <= 0:
		return errors.New("discord send timeout must be positive")
	case t.CommandQueueCap < 1:
		return errors.New("command queue capacity must be positive")
	case t.CommandEnqueueDeadline < t.DBPeekTimeout+t.DiscordSendTimeout+t.DBTxTimeout:
		return errors.New("command enqueue deadline must cover one full delivery unit (peek + send + tx)")
	case t.InteractionWaitTimeout < t.CommandEnqueueDeadline+t.DBTxTimeout:
		return errors.New("interaction wait timeout must cover enqueue deadline + command tx")
	case t.ShutdownGrace < t.DBPeekTimeout+t.DiscordSendTimeout+t.DBTxTimeout:
		return errors.New("shutdown grace must cover one full delivery unit")
	case t.ShutdownCancelWait <= 0 || t.ShutdownGatewayClose <= 0 || t.ShutdownDBClose <= 0:
		return errors.New("shutdown phase timeouts must be positive")
	case t.ShutdownGrace+t.ShutdownCancelWait+t.ShutdownGatewayClose+t.ShutdownDBClose >= FlyKillTimeout:
		return errors.New("total shutdown budget must remain strictly below Fly kill_timeout")
	case t.IdentifyMinInterval <= 0 || t.IdentifyMaxPer24h <= 0 || t.IdentifyMaxPer24h >= 1000:
		return errors.New("identify rate limiter bounds must protect Discord 1000/24h limit")
	case t.SessionStartMinRemain < 1:
		return errors.New("session start minimum remaining threshold must be positive")
	case t.PurgeBatchLimit < 1 || t.MaxSleep <= 0 || t.RendererMaxRetrySpan <= 0:
		return errors.New("scheduler and renderer parameters must be positive")
	case t.StartupRetryInitial <= 0 || t.StartupRetryMax < t.StartupRetryInitial:
		return errors.New("startup retry bounds invalid")
	case t.LoopBackoffInitial <= 0 || t.LoopBackoffMax < t.LoopBackoffInitial:
		return errors.New("loop backoff bounds invalid")
	case t.OutboxBackoffInitial <= 0 || t.OutboxBackoffMax < t.OutboxBackoffInitial:
		return errors.New("outbox backoff bounds invalid")
	default:
		return nil
	}
}
