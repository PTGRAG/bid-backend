-- +goose Up
-- Cancelled auctions stay cancelled. Applied at startup by database.EnsureSafeSchema
-- (platform/database/postgres.go); this file mirrors it.
--
-- Why: setting a cancelled auction back to 'active' by hand made the every-minute draw job treat
-- it as just closed (its close time had passed), pick a winner from the old bids and text them.

ALTER TABLE auctions ADD COLUMN IF NOT EXISTS cancelled_at TIMESTAMPTZ;
UPDATE auctions SET cancelled_at = updated_at WHERE status = 'cancelled' AND cancelled_at IS NULL;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION auctions_guard_cancelled() RETURNS trigger AS $fn$
BEGIN
	-- Deliberate reopen: SET LOCAL carra.allow_uncancel = 'on' in the same transaction.
	IF COALESCE(current_setting('carra.allow_uncancel', true), '') = 'on' THEN
		RETURN NEW;
	END IF;
	IF OLD.cancelled_at IS NOT NULL THEN
		NEW.cancelled_at := OLD.cancelled_at;
	END IF;
	IF NEW.status = 'cancelled' AND NEW.cancelled_at IS NULL THEN
		NEW.cancelled_at := NOW();
	END IF;
	IF OLD.status = 'cancelled' AND NEW.status <> 'cancelled' THEN
		RAISE EXCEPTION 'auction % is cancelled and cannot be set to %. Create a new auction instead.', OLD.id, NEW.status
			USING ERRCODE = 'check_violation';
	END IF;
	RETURN NEW;
END
$fn$ LANGUAGE plpgsql;
-- +goose StatementEnd

DROP TRIGGER IF EXISTS trg_auctions_guard_cancelled ON auctions;
CREATE TRIGGER trg_auctions_guard_cancelled BEFORE UPDATE ON auctions
	FOR EACH ROW EXECUTE FUNCTION auctions_guard_cancelled();

-- +goose Down
DROP TRIGGER IF EXISTS trg_auctions_guard_cancelled ON auctions;
DROP FUNCTION IF EXISTS auctions_guard_cancelled();
ALTER TABLE auctions DROP COLUMN IF EXISTS cancelled_at;
