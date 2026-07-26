-- Reverting to "a payments row means a successful payment" requires deleting the
-- rows that only exist under the new model. This is intentionally destructive:
-- pending_review and rejected payments have no representation in the old schema
-- and cannot coexist with an unconditional UNIQUE(bill_id).
DROP INDEX IF EXISTS idx_payments_status;

DELETE FROM payments WHERE status <> 'verified';

DROP INDEX IF EXISTS uq_payment_per_bill_active;
ALTER TABLE payments ADD CONSTRAINT payments_bill_id_key UNIQUE (bill_id);

ALTER TABLE payments DROP CONSTRAINT IF EXISTS payments_status_check;
ALTER TABLE payments
    DROP COLUMN IF EXISTS review_notes,
    DROP COLUMN IF EXISTS review_reason,
    DROP COLUMN IF EXISTS reviewed_at,
    DROP COLUMN IF EXISTS reviewed_by,
    DROP COLUMN IF EXISTS status;
