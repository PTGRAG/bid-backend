-- +goose Up
-- Payments that captured money but gave the customer nothing (ticket paid after close, winner
-- payment late or twice) are flagged for a staff refund. Winner checkouts keep their Chapa page so
-- a second click reuses it. At most one open refund per payment.

ALTER TABLE payments ADD COLUMN IF NOT EXISTS needs_refund BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE payments ADD COLUMN IF NOT EXISTS checkout_url TEXT NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS idx_payments_needs_refund ON payments (updated_at DESC) WHERE needs_refund;
CREATE UNIQUE INDEX IF NOT EXISTS ux_refund_records_open_tx_ref ON refund_records (tx_ref)
  WHERE status IN ('pending', 'processing', 'success');

-- +goose Down
DROP INDEX IF EXISTS ux_refund_records_open_tx_ref;
DROP INDEX IF EXISTS idx_payments_needs_refund;
ALTER TABLE payments DROP COLUMN IF EXISTS checkout_url;
ALTER TABLE payments DROP COLUMN IF EXISTS needs_refund;
