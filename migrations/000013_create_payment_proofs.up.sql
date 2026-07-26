-- Modules 06 + 10 merge, step 2: manual_payment_submissions collapses into a
-- proof-only child of payments.
--
-- Everything the old table carried about *who owes what and where the claim
-- stands* (owner_id, bill_id, tenant_id, status, review_reason, review_notes,
-- reviewed_by, reviewed_at) now lives on `payments` and is reachable through
-- payment_id. What is left is genuinely about the proof file itself, plus what
-- an AI scan read out of it.
--
-- DATA DECISION: dropped, not migrated. Module 10 shipped in the immediately
-- preceding commit, there is no frontend consuming it yet, and the only data
-- loader (cmd/seed) begins with TRUNCATE. Converting rows would also require
-- mapping statuses that have no target ('cancelled' has no equivalent in the
-- three-value payments lifecycle) for zero rows anybody depends on.
DROP TABLE IF EXISTS manual_payment_submissions;

CREATE TABLE IF NOT EXISTS payment_proofs (
    id                            UUID         PRIMARY KEY DEFAULT gen_random_uuid(),

    -- The sole FK. Owner/tenant/bill scoping is inherited by joining payments,
    -- so this table never duplicates (and never disagrees with) those IDs.
    payment_id                    UUID         NOT NULL REFERENCES payments(id) ON DELETE CASCADE,

    -- Object-store KEY for the proof file, never a public URL. NOT NULL: a proof
    -- row without a proof is meaningless, and the row is now inserted in the same
    -- transaction as its payment, so the old insert-then-link-then-compensating-
    -- delete sequence (which could leave a proofless row blocking retries) is gone.
    proof_object_key              VARCHAR(255) NOT NULL,

    -- Free-text context from whoever submitted the proof.
    submitter_notes               TEXT,

    -- AI-extracted fields. All NULLABLE, because extraction is asynchronous:
    -- nothing can be populated at insert time. `extracted_amount` and
    -- `extracted_transfer_date` are the two values a scan MUST produce; that is
    -- enforced by the scanner (a scan that cannot read both lands
    -- ai_status='failed' / ai_recommendation='not_ok'), not by a column
    -- constraint, since a failed scan still needs its row.
    extracted_amount              INTEGER,
    extracted_transfer_date       TIMESTAMPTZ,
    extracted_payment_method      VARCHAR(50),
    extracted_sender_name         VARCHAR(150),
    extracted_sender_bank         VARCHAR(150),
    extracted_destination_account VARCHAR(150),
    extracted_reference_number    VARCHAR(150),

    -- AI verdict. ai_recommendation is the headline the owner sees; the three
    -- booleans are the checks behind it, so the review UI can say *why* a proof
    -- looks wrong. Each is NULL when the check could not be evaluated, which is
    -- distinct from false ("evaluated and failed").
    ai_recommendation             VARCHAR(20),
    ai_amount_matches             BOOLEAN,
    ai_date_valid                 BOOLEAN,
    ai_destination_matches        BOOLEAN,
    ai_notes                      TEXT,

    -- Async-scan bookkeeping.
    ai_status                     VARCHAR(20)  NOT NULL DEFAULT 'pending',
    ai_scanned_at                 TIMESTAMPTZ,
    -- Incremented when a worker claims the row, before the scan runs, so a crash
    -- mid-scan burns one attempt instead of looping forever.
    ai_attempts                   SMALLINT     NOT NULL DEFAULT 0,

    created_at                    TIMESTAMPTZ  NOT NULL DEFAULT now(),
    updated_at                    TIMESTAMPTZ  NOT NULL DEFAULT now(),

    CONSTRAINT payment_proofs_ai_status_check
        CHECK (ai_status IN ('pending', 'done', 'failed')),
    CONSTRAINT payment_proofs_ai_recommendation_check
        CHECK (ai_recommendation IS NULL OR ai_recommendation IN ('ok', 'not_ok'))
);

-- One proof per payment. A tenant who uploads the wrong screenshot re-submits,
-- which REPLACES this row's key and resets the AI fields rather than adding a
-- second proof, so uniqueness here is unconditional.
CREATE UNIQUE INDEX IF NOT EXISTS uq_payment_proof_per_payment
    ON payment_proofs (payment_id);

-- The scan worker's claim query. Partial, so the index covers only the queue and
-- shrinks back to nothing once everything is scanned.
CREATE INDEX IF NOT EXISTS idx_payment_proofs_scan_queue
    ON payment_proofs (created_at)
    WHERE ai_status = 'pending';
