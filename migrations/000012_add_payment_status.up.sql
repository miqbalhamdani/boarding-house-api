-- Modules 06 + 10 merge, step 1: `payments` becomes the single source of truth
-- for the whole payment lifecycle.
--
-- Before this migration, a payments row existed only for a successful payment
-- ("existence == success"), and a parallel manual_payment_submissions table
-- carried the pending/approved/rejected lifecycle for tenant-submitted proofs.
-- Two tables tracking one concept meant two write paths, two amount checks, and
-- a documented orphan-pending bug. Now a payment row is created the moment a
-- payment is claimed, and `status` says whether it counts.
--
-- Only status = 'verified' means money received: it is the only status that
-- marks the bill paid, activates a tenancy, or contributes to revenue.

-- 1. status: add NULLABLE, backfill, then constrain. Adding NOT NULL in one
--    step on a populated table either fails or forces a table rewrite.
ALTER TABLE payments ADD COLUMN IF NOT EXISTS status VARCHAR(20);

-- Every pre-existing row was, by the old schema's own definition, a successful
-- payment. That is the entire backfill.
UPDATE payments SET status = 'verified' WHERE status IS NULL;

ALTER TABLE payments ALTER COLUMN status SET NOT NULL;
-- DEFAULT 'verified' keeps legacy/ad-hoc INSERTs behaving exactly as before.
-- Application code always sets status explicitly.
ALTER TABLE payments ALTER COLUMN status SET DEFAULT 'verified';

ALTER TABLE payments ADD CONSTRAINT payments_status_check
    CHECK (status IN ('pending_review', 'verified', 'rejected'));

-- 2. Review provenance, absorbed from manual_payment_submissions.
ALTER TABLE payments
    ADD COLUMN IF NOT EXISTS reviewed_by   UUID REFERENCES owner_users(id),
    ADD COLUMN IF NOT EXISTS reviewed_at   TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS review_reason VARCHAR(80),
    ADD COLUMN IF NOT EXISTS review_notes  TEXT;

-- 3. Replace UNIQUE(bill_id) with a partial unique index: at most ONE *active*
--    (pending_review or verified) payment per bill, restating BR-030, while a
--    rejected payment no longer blocks the tenant from submitting a corrected
--    proof. Create the replacement BEFORE dropping the old constraint so there
--    is never a window without a duplicate guard.
CREATE UNIQUE INDEX IF NOT EXISTS uq_payment_per_bill_active
    ON payments (bill_id)
    WHERE status IN ('pending_review', 'verified');

-- The old table-level UNIQUE(bill_id) is a CONSTRAINT backed by an index of the
-- same name, so it must be dropped as a constraint (DROP INDEX fails on it).
-- Verify with `\d payments` that no unique index on bill_id other than
-- uq_payment_per_bill_active survives: if Postgres named the constraint
-- something other than payments_bill_id_key, the IF EXISTS below silently
-- no-ops and retry-after-rejection would keep failing with a 409.
ALTER TABLE payments DROP CONSTRAINT IF EXISTS payments_bill_id_key;

-- 4. Owner review-queue lookups filter on status.
CREATE INDEX IF NOT EXISTS idx_payments_status ON payments (status);
