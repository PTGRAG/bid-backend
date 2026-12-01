package database

import (
	"log/slog"

	"gorm.io/gorm"
)

// paymentRefundSchemaSQL adds the refund follow-up columns on payments and stops two open refunds
// for one payment (see migrations/00022_payment_refund_flags.sql). Every statement is idempotent.
var paymentRefundSchemaSQL = []string{
	`ALTER TABLE payments ADD COLUMN IF NOT EXISTS needs_refund BOOLEAN NOT NULL DEFAULT false`,
	`ALTER TABLE payments ADD COLUMN IF NOT EXISTS checkout_url TEXT NOT NULL DEFAULT ''`,
	`CREATE INDEX IF NOT EXISTS idx_payments_needs_refund ON payments (updated_at DESC) WHERE needs_refund`,
	`CREATE UNIQUE INDEX IF NOT EXISTS ux_refund_records_open_tx_ref ON refund_records (tx_ref)
		WHERE status IN ('pending', 'processing', 'success')`,
}

func ensurePaymentRefundSchema(db *gorm.DB) {
	for _, stmt := range paymentRefundSchemaSQL {
		if err := db.Exec(stmt).Error; err != nil {
			slog.Error("database: payment refund schema patch failed", "error", err)
		}
	}
}
