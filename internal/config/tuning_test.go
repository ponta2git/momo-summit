package config_test

import (
	"testing"
	"time"

	"momo-summit/internal/config"
)

func TestDefaultTuningValid(t *testing.T) {
	t.Parallel()
	if err := config.DefaultTuning().Validate(); err != nil {
		t.Fatalf("DefaultTuning().Validate() failed: %v", err)
	}
}

func TestTuningBudgetBoundaries(t *testing.T) {
	t.Parallel()

	// Leave exactly the required capacity and time in each interacting budget.
	edge := config.DefaultTuning()
	edge.DBMaxIdleConns = edge.DBMaxOpenConns
	edge.DBConnMaxIdle = time.Nanosecond
	edge.DBReadConcurrency = edge.DBMaxOpenConns - 1
	edge.DBLockTimeout = edge.DBStatementTimeout
	edge.DBTxTimeout = edge.DBConnectTimeout + edge.DBStatementTimeout
	edge.StartupRetryMax = edge.StartupRetryInitial
	edge.LoopBackoffMax = edge.LoopBackoffInitial
	edge.OutboxBackoffMax = edge.OutboxBackoffInitial
	edge.DiscordAckTimeout = 3*time.Second - time.Nanosecond
	delivery := edge.DBPeekTimeout + edge.DiscordSendTimeout + edge.DBTxTimeout
	edge.CommandEnqueueDeadline = delivery
	edge.InteractionWaitTimeout = delivery + edge.DBTxTimeout
	edge.ShutdownGrace = delivery
	edge.ShutdownDBClose = config.FlyKillTimeout - delivery - edge.ShutdownCancelWait - edge.ShutdownGatewayClose - time.Nanosecond
	edge.IdentifyMaxPer24h = 999
	if err := edge.Validate(); err != nil {
		t.Fatalf("valid boundary configuration rejected: %v", err)
	}

	tests := []struct {
		name   string
		change func(*config.Tuning)
	}{
		{"idle pool exceeds open pool", func(v *config.Tuning) { v.DBMaxIdleConns++ }},
		{"idle connections never expire", func(v *config.Tuning) { v.DBConnMaxIdle = 0 }},
		{"no reader capacity", func(v *config.Tuning) { v.DBReadConcurrency = 0 }},
		{"no writer capacity", func(v *config.Tuning) { v.DBReadConcurrency++ }},
		{"lock outlasts statement", func(v *config.Tuning) { v.DBLockTimeout++ }},
		{"transaction cannot fit connect and statement", func(v *config.Tuning) { v.DBTxTimeout-- }},
		{"startup retry max below initial", func(v *config.Tuning) { v.StartupRetryMax-- }},
		{"loop backoff max below initial", func(v *config.Tuning) { v.LoopBackoffMax-- }},
		{"outbox backoff max below initial", func(v *config.Tuning) { v.OutboxBackoffMax-- }},
		{"ack reaches three seconds", func(v *config.Tuning) { v.DiscordAckTimeout++ }},
		{"enqueue cannot fit a delivery", func(v *config.Tuning) { v.CommandEnqueueDeadline-- }},
		{"interaction cannot fit enqueue and transaction", func(v *config.Tuning) { v.InteractionWaitTimeout-- }},
		{"shutdown cannot drain a delivery", func(v *config.Tuning) { v.ShutdownGrace-- }},
		{"shutdown reaches kill timeout", func(v *config.Tuning) { v.ShutdownDBClose++ }},
		{"identify reaches daily limit", func(v *config.Tuning) { v.IdentifyMaxPer24h++ }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := edge
			tc.change(&v)
			if err := v.Validate(); err == nil {
				t.Fatal("accepted configuration beyond the budget boundary")
			}
		})
	}
}
