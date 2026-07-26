package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/iqbal-hamdani/go-backend/internal/model"
)

// paymentProofColumns is the canonical column list/order for scanning a proof.
const paymentProofColumns = `
	pp.id, pp.payment_id, pp.proof_object_key, pp.submitter_notes,
	pp.extracted_amount, pp.extracted_transfer_date, pp.extracted_payment_method,
	pp.extracted_sender_name, pp.extracted_sender_bank,
	pp.extracted_destination_account, pp.extracted_reference_number,
	pp.ai_recommendation, pp.ai_amount_matches, pp.ai_date_valid,
	pp.ai_destination_matches, pp.ai_notes, pp.ai_status, pp.ai_scanned_at,
	pp.ai_attempts, pp.created_at, pp.updated_at`

// PaymentProofRepository persists the proof file attached to a payment and the
// results of the asynchronous AI scan over it.
type PaymentProofRepository interface {
	// Insert writes the proof. It takes a transaction rather than the pool on
	// purpose: a proof must be committed together with its payment, so there is no
	// way to write a payment whose proof never landed (or vice versa).
	Insert(ctx context.Context, tx pgx.Tx, p model.PaymentProof) (*model.PaymentProof, error)
	// Replace swaps the proof file on an existing payment and resets the whole AI
	// verdict back to pending, so a re-submitted receipt is re-scanned instead of
	// inheriting the previous file's verdict.
	Replace(ctx context.Context, tx pgx.Tx, paymentID, objectKey string, notes *string) (*model.PaymentProof, error)
	// GetForPayment returns the proof for an owner's payment, or ErrNotFound. The
	// owner_id predicate is applied through the parent payment.
	GetForPayment(ctx context.Context, paymentID, ownerID string) (*model.PaymentProof, error)

	// ClaimPending atomically claims up to limit unscanned proofs for one worker
	// pass, incrementing ai_attempts. FOR UPDATE SKIP LOCKED makes concurrent
	// workers (including separate API replicas) safe without a lock table.
	ClaimPending(ctx context.Context, limit, maxAttempts int) ([]model.ProofScanClaim, error)
	// ScanTarget returns the authoritative figures an extracted proof is checked
	// against: the bill amount the payment must equal and the billing window the
	// transfer date must fall within.
	ScanTarget(ctx context.Context, paymentID string) (*model.ProofScanTarget, error)
	// RecordOutcome writes back a scan attempt's result.
	RecordOutcome(ctx context.Context, proofID string, o model.ProofScanOutcome, scannedAt time.Time) error
}

type paymentProofRepository struct {
	pool *pgxpool.Pool
}

// NewPaymentProofRepository returns a Postgres-backed PaymentProofRepository.
func NewPaymentProofRepository(pool *pgxpool.Pool) PaymentProofRepository {
	return &paymentProofRepository{pool: pool}
}

func paymentProofScanTargets(p *model.PaymentProof) []any {
	return []any{
		&p.ID, &p.PaymentID, &p.ProofObjectKey, &p.SubmitterNotes,
		&p.ExtractedAmount, &p.ExtractedTransferDate, &p.ExtractedPaymentMethod,
		&p.ExtractedSenderName, &p.ExtractedSenderBank,
		&p.ExtractedDestinationAccount, &p.ExtractedReferenceNumber,
		&p.AIRecommendation, &p.AIAmountMatches, &p.AIDateValid,
		&p.AIDestinationMatches, &p.AINotes, &p.AIStatus, &p.AIScannedAt,
		&p.AIAttempts, &p.CreatedAt, &p.UpdatedAt,
	}
}

func scanPaymentProof(row pgx.Row) (*model.PaymentProof, error) {
	var p model.PaymentProof
	err := row.Scan(paymentProofScanTargets(&p)...)
	return &p, err
}

func (r *paymentProofRepository) Insert(ctx context.Context, tx pgx.Tx, p model.PaymentProof) (*model.PaymentProof, error) {
	const q = `
		INSERT INTO payment_proofs AS pp (payment_id, proof_object_key, submitter_notes)
		VALUES ($1, $2, $3)
		RETURNING ` + paymentProofColumns

	out, err := scanPaymentProof(tx.QueryRow(ctx, q, p.PaymentID, p.ProofObjectKey, p.SubmitterNotes))
	if err != nil {
		return nil, fmt.Errorf("insert payment proof: %w", err)
	}
	return out, nil
}

func (r *paymentProofRepository) Replace(ctx context.Context, tx pgx.Tx, paymentID, objectKey string, notes *string) (*model.PaymentProof, error) {
	// Every ai_* field is cleared, not just the verdict: leaving a stale
	// extracted_amount next to a new file would show the owner figures that came
	// from a receipt that is no longer attached.
	const q = `
		UPDATE payment_proofs AS pp
		SET proof_object_key = $2,
			submitter_notes = $3,
			extracted_amount = NULL,
			extracted_transfer_date = NULL,
			extracted_payment_method = NULL,
			extracted_sender_name = NULL,
			extracted_sender_bank = NULL,
			extracted_destination_account = NULL,
			extracted_reference_number = NULL,
			ai_recommendation = NULL,
			ai_amount_matches = NULL,
			ai_date_valid = NULL,
			ai_destination_matches = NULL,
			ai_notes = NULL,
			ai_status = 'pending',
			ai_scanned_at = NULL,
			ai_attempts = 0,
			updated_at = now()
		WHERE pp.payment_id = $1
		RETURNING ` + paymentProofColumns

	out, err := scanPaymentProof(tx.QueryRow(ctx, q, paymentID, objectKey, notes))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("replace payment proof: %w", err)
	}
	return out, nil
}

func (r *paymentProofRepository) GetForPayment(ctx context.Context, paymentID, ownerID string) (*model.PaymentProof, error) {
	const q = `
		SELECT ` + paymentProofColumns + `
		FROM payment_proofs pp
		JOIN payments p ON p.id = pp.payment_id
		WHERE pp.payment_id = $1 AND p.owner_id = $2`

	out, err := scanPaymentProof(r.pool.QueryRow(ctx, q, paymentID, ownerID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get payment proof: %w", err)
	}
	return out, nil
}

func (r *paymentProofRepository) ClaimPending(ctx context.Context, limit, maxAttempts int) ([]model.ProofScanClaim, error) {
	// The attempt counter is incremented and committed before the scan runs, so a
	// worker that dies mid-scan burns one attempt rather than re-claiming the same
	// row forever. maxAttempts is the poison-pill backstop.
	const q = `
		WITH claimed AS (
			SELECT id FROM payment_proofs
			WHERE ai_status = 'pending' AND ai_attempts < $2
			ORDER BY created_at
			LIMIT $1
			FOR UPDATE SKIP LOCKED
		)
		UPDATE payment_proofs pp
		SET ai_attempts = pp.ai_attempts + 1, updated_at = now()
		FROM claimed c
		WHERE pp.id = c.id
		RETURNING pp.id, pp.payment_id, pp.proof_object_key, pp.ai_attempts`

	rows, err := r.pool.Query(ctx, q, limit, maxAttempts)
	if err != nil {
		return nil, fmt.Errorf("claim pending proofs: %w", err)
	}
	defer rows.Close()

	claims := []model.ProofScanClaim{}
	for rows.Next() {
		var c model.ProofScanClaim
		if err := rows.Scan(&c.ProofID, &c.PaymentID, &c.ProofObjectKey, &c.Attempts); err != nil {
			return nil, fmt.Errorf("scan proof claim: %w", err)
		}
		claims = append(claims, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("claim pending proofs: %w", err)
	}
	return claims, nil
}

func (r *paymentProofRepository) ScanTarget(ctx context.Context, paymentID string) (*model.ProofScanTarget, error) {
	const q = `
		SELECT p.amount, b.billing_period_start, b.due_date
		FROM payments p
		JOIN bills b ON b.id = p.bill_id
		WHERE p.id = $1`

	var t model.ProofScanTarget
	err := r.pool.QueryRow(ctx, q, paymentID).Scan(&t.ExpectedAmount, &t.BillingPeriodStart, &t.DueDate)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get proof scan target: %w", err)
	}
	return &t, nil
}

func (r *paymentProofRepository) RecordOutcome(ctx context.Context, proofID string, o model.ProofScanOutcome, scannedAt time.Time) error {
	const q = `
		UPDATE payment_proofs
		SET ai_status = $2,
			ai_recommendation = $3,
			ai_notes = $4,
			ai_amount_matches = $5,
			ai_date_valid = $6,
			ai_destination_matches = $7,
			extracted_amount = $8,
			extracted_transfer_date = $9,
			extracted_payment_method = $10,
			extracted_sender_name = $11,
			extracted_sender_bank = $12,
			extracted_destination_account = $13,
			extracted_reference_number = $14,
			ai_scanned_at = $15,
			updated_at = now()
		WHERE id = $1`

	tag, err := r.pool.Exec(ctx, q, proofID,
		o.AIStatus, o.AIRecommendation, o.AINotes,
		o.AmountMatches, o.DateValid, o.DestinationMatches,
		o.Amount, o.TransferDate, o.PaymentMethod, o.SenderName, o.SenderBank,
		o.DestinationAccount, o.ReferenceNumber, scannedAt,
	)
	if err != nil {
		return fmt.Errorf("record proof scan outcome: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// nullableText returns nil for an empty string so optional text columns persist
// as NULL rather than "".
func nullableText(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
