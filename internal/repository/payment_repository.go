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

// ErrDuplicatePayment maps the uq_payment_per_bill_active violation (BR-030): the
// bill already has an active payment — either a verified one, or a pending claim
// awaiting review. A rejected payment does not trigger this, so a corrected
// re-submission is always possible.
var ErrDuplicatePayment = errors.New("an active payment already exists for this bill")

// paymentColumns is the canonical column list/order for scanning a payment row,
// aliased so it can be reused in the joined list/detail queries.
const paymentColumns = `
	p.id, p.owner_id, p.bill_id, p.tenant_id, p.room_id, p.amount, p.payment_date,
	p.payment_method, p.payment_source, p.gateway_transaction_id, p.reference_number,
	p.notes, p.status, p.review_reason, p.review_notes, p.reviewed_by, p.reviewed_at,
	p.created_at, p.updated_at`

// paymentJoinColumns adds the denormalized tenant/room/bill fields the owner
// review queue displays. COALESCE keeps them zero-valued rather than NULL when a
// join misses.
const paymentJoinColumns = `
	COALESCE(t.full_name, '')    AS tenant_name,
	COALESCE(rm.room_number, '') AS room_number,
	COALESCE(b.billing_month, '') AS billing_month,
	COALESCE(b.amount, 0)        AS bill_amount`

const paymentJoins = `
	FROM payments p
	LEFT JOIN bills b   ON b.id = p.bill_id
	LEFT JOIN tenants t ON t.id = p.tenant_id
	LEFT JOIN rooms rm  ON rm.id = p.room_id`

// PaymentRepository defines persistence operations for payments. Every method
// filters by owner_id to enforce owner isolation (BR-001).
type PaymentRepository interface {
	// List returns owner-scoped payments. f.Status must already be resolved by the
	// caller; an empty Status matches every status, so the service — not the
	// repository — owns the "unset means verified" policy.
	List(ctx context.Context, ownerID string, f model.ListPaymentsFilter) (*model.ListPaymentsResult, error)
	// GetByID returns a payment of any status. Reading a single pending payment is
	// a legitimate review-screen operation and cannot leak into a revenue total,
	// so there is deliberately no status predicate here.
	GetByID(ctx context.Context, id, ownerID string) (*model.Payment, error)
	// GetLatestForBill returns the most recent payment for a bill within a
	// tenant+owner scope, so a tenant can see the state of their own claim.
	GetLatestForBill(ctx context.Context, billID, tenantID, ownerID string) (*model.Payment, error)

	// BeginTx starts the transaction that wraps payment creation/verification, the
	// bill status update, and first-payment activation as one atomic unit.
	BeginTx(ctx context.Context) (pgx.Tx, error)

	// BillForUpdate locks the owner's bill row and returns it, so the payment
	// amount/status checks are race-safe against concurrent payment attempts.
	BillForUpdate(ctx context.Context, tx pgx.Tx, billID, ownerID string) (*model.Bill, error)
	// ActivePaymentForBillForUpdate locks and returns the bill's active
	// (pending_review or verified) payment, or ErrNotFound when there is none.
	ActivePaymentForBillForUpdate(ctx context.Context, tx pgx.Tx, billID, ownerID string) (*model.Payment, error)
	// PaymentForUpdate locks a single payment for review.
	PaymentForUpdate(ctx context.Context, tx pgx.Tx, id, ownerID string) (*model.Payment, error)

	// InsertPayment writes a payment in the status the caller sets. It returns
	// ErrDuplicatePayment when uq_payment_per_bill_active rejects a second active
	// payment for the bill (BR-030).
	InsertPayment(ctx context.Context, tx pgx.Tx, p model.Payment) (*model.Payment, error)
	// MarkVerified flips a pending payment to verified and stamps the reviewer.
	// The status='pending_review' predicate makes it a no-op (ErrNotFound) when a
	// concurrent review already resolved the payment.
	MarkVerified(ctx context.Context, tx pgx.Tx, id, ownerID, reviewerID, reviewNotes string, paymentDate, reviewedAt time.Time) error
	// MarkRejected flips a pending payment to rejected with a required reason. No
	// bill status changes.
	MarkRejected(ctx context.Context, id, ownerID, reviewerID, reason, reviewNotes string, reviewedAt time.Time) error
	// TouchPending refreshes the mutable fields of a pending payment when a tenant
	// re-submits a corrected proof for the same bill.
	TouchPending(ctx context.Context, tx pgx.Tx, id, ownerID, paymentMethod string, notes *string) error

	// MarkBillPaid flips a bill to paid and stamps paid_at (BR-029).
	MarkBillPaid(ctx context.Context, tx pgx.Tx, billID, ownerID string, paidAt time.Time) error

	// AssignmentStatusForUpdate locks the assignment and returns its status so
	// the service can decide whether this is the activating first payment.
	AssignmentStatusForUpdate(ctx context.Context, tx pgx.Tx, assignmentID, ownerID string) (string, error)
	ActivateAssignment(ctx context.Context, tx pgx.Tx, assignmentID, ownerID string) error
	ActivateTenant(ctx context.Context, tx pgx.Tx, tenantID, ownerID string) error
	OccupyRoom(ctx context.Context, tx pgx.Tx, roomID, ownerID string) error
}

type paymentRepository struct {
	pool *pgxpool.Pool
}

// NewPaymentRepository returns a Postgres-backed PaymentRepository.
func NewPaymentRepository(pool *pgxpool.Pool) PaymentRepository {
	return &paymentRepository{pool: pool}
}

// paymentScanTargets returns the scan destinations for paymentColumns, in order.
// Every query that selects paymentColumns scans through this helper, so adding a
// column cannot leave one call site behind — a mismatch that pgx would only
// report at runtime.
func paymentScanTargets(p *model.Payment) []any {
	return []any{
		&p.ID, &p.OwnerID, &p.BillID, &p.TenantID, &p.RoomID, &p.Amount,
		&p.PaymentDate, &p.PaymentMethod, &p.PaymentSource, &p.GatewayTransactionID,
		&p.ReferenceNumber, &p.Notes, &p.Status, &p.ReviewReason, &p.ReviewNotes,
		&p.ReviewedBy, &p.ReviewedAt, &p.CreatedAt, &p.UpdatedAt,
	}
}

// paymentJoinScanTargets returns the scan destinations for paymentJoinColumns.
func paymentJoinScanTargets(p *model.Payment) []any {
	return []any{&p.TenantName, &p.RoomNumber, &p.BillingMonth, &p.BillAmount}
}

func scanPayment(row pgx.Row) (*model.Payment, error) {
	var p model.Payment
	err := row.Scan(paymentScanTargets(&p)...)
	return &p, err
}

func scanPaymentWithJoins(row pgx.Row) (*model.Payment, error) {
	var p model.Payment
	err := row.Scan(append(paymentScanTargets(&p), paymentJoinScanTargets(&p)...)...)
	return &p, err
}

func (r *paymentRepository) List(ctx context.Context, ownerID string, f model.ListPaymentsFilter) (*model.ListPaymentsResult, error) {
	if f.Page < 1 {
		f.Page = 1
	}
	if f.Limit < 1 || f.Limit > 100 {
		f.Limit = 20
	}
	offset := (f.Page - 1) * f.Limit

	const q = `
		SELECT ` + paymentColumns + `,
			` + paymentJoinColumns + `,
			COUNT(*) OVER() AS total_count
		` + paymentJoins + `
		WHERE p.owner_id = $1
			AND ($2 = '' OR p.status = $2)
			AND ($3 = '' OR p.tenant_id::text = $3)
			AND ($4 = '' OR to_char(p.payment_date, 'YYYY-MM') = $4)
		ORDER BY p.payment_date DESC
		LIMIT $5 OFFSET $6`

	rows, err := r.pool.Query(ctx, q, ownerID, f.Status, f.TenantID, f.Month, f.Limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list payments: %w", err)
	}
	defer rows.Close()

	payments := []*model.Payment{}
	var total int
	for rows.Next() {
		var p model.Payment
		targets := append(paymentScanTargets(&p), paymentJoinScanTargets(&p)...)
		targets = append(targets, &total)
		if err := rows.Scan(targets...); err != nil {
			return nil, fmt.Errorf("scan payment: %w", err)
		}
		payments = append(payments, &p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list payments: %w", err)
	}

	return &model.ListPaymentsResult{
		Payments: payments,
		Total:    total,
		Page:     f.Page,
		Limit:    f.Limit,
	}, nil
}

func (r *paymentRepository) GetByID(ctx context.Context, id, ownerID string) (*model.Payment, error) {
	const q = `
		SELECT ` + paymentColumns + `,
			` + paymentJoinColumns + `
		` + paymentJoins + `
		WHERE p.id = $1 AND p.owner_id = $2`

	p, err := scanPaymentWithJoins(r.pool.QueryRow(ctx, q, id, ownerID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get payment by id: %w", err)
	}
	return p, nil
}

func (r *paymentRepository) GetLatestForBill(ctx context.Context, billID, tenantID, ownerID string) (*model.Payment, error) {
	const q = `
		SELECT ` + paymentColumns + `,
			` + paymentJoinColumns + `
		` + paymentJoins + `
		WHERE p.bill_id = $1 AND p.tenant_id = $2 AND p.owner_id = $3
		ORDER BY p.created_at DESC
		LIMIT 1`

	p, err := scanPaymentWithJoins(r.pool.QueryRow(ctx, q, billID, tenantID, ownerID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get latest payment for bill: %w", err)
	}
	return p, nil
}

func (r *paymentRepository) BeginTx(ctx context.Context) (pgx.Tx, error) {
	return r.pool.Begin(ctx)
}

func (r *paymentRepository) BillForUpdate(ctx context.Context, tx pgx.Tx, billID, ownerID string) (*model.Bill, error) {
	const q = `
		SELECT
			id, owner_id, tenant_id, room_id, room_assignment_id, bill_number, bill_type,
			billing_month, billing_period_start, billing_period_end, amount, due_date,
			status, paid_at, created_at, updated_at
		FROM bills
		WHERE id = $1 AND owner_id = $2 AND deleted_at IS NULL
		FOR UPDATE`

	var b model.Bill
	err := tx.QueryRow(ctx, q, billID, ownerID).Scan(
		&b.ID, &b.OwnerID, &b.TenantID, &b.RoomID, &b.RoomAssignmentID,
		&b.BillNumber, &b.BillType, &b.BillingMonth, &b.BillingPeriodStart,
		&b.BillingPeriodEnd, &b.Amount, &b.DueDate, &b.Status, &b.PaidAt,
		&b.CreatedAt, &b.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("lock bill: %w", err)
	}
	return &b, nil
}

func (r *paymentRepository) ActivePaymentForBillForUpdate(ctx context.Context, tx pgx.Tx, billID, ownerID string) (*model.Payment, error) {
	// uq_payment_per_bill_active guarantees at most one such row.
	const q = `
		SELECT ` + paymentColumns + `
		FROM payments p
		WHERE p.bill_id = $1 AND p.owner_id = $2
			AND p.status IN ('pending_review', 'verified')
		FOR UPDATE`

	p, err := scanPayment(tx.QueryRow(ctx, q, billID, ownerID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("lock active payment for bill: %w", err)
	}
	return p, nil
}

func (r *paymentRepository) PaymentForUpdate(ctx context.Context, tx pgx.Tx, id, ownerID string) (*model.Payment, error) {
	const q = `
		SELECT ` + paymentColumns + `
		FROM payments p
		WHERE p.id = $1 AND p.owner_id = $2
		FOR UPDATE`

	p, err := scanPayment(tx.QueryRow(ctx, q, id, ownerID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("lock payment: %w", err)
	}
	return p, nil
}

func (r *paymentRepository) InsertPayment(ctx context.Context, tx pgx.Tx, p model.Payment) (*model.Payment, error) {
	const q = `
		INSERT INTO payments AS p (
			owner_id, bill_id, tenant_id, room_id, amount, payment_date,
			payment_method, payment_source, gateway_transaction_id, reference_number,
			notes, status, reviewed_by, reviewed_at, review_notes
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
		RETURNING ` + paymentColumns

	out, err := scanPayment(tx.QueryRow(ctx, q,
		p.OwnerID, p.BillID, p.TenantID, p.RoomID, p.Amount, p.PaymentDate,
		p.PaymentMethod, p.PaymentSource, p.GatewayTransactionID, p.ReferenceNumber,
		p.Notes, p.Status, p.ReviewedBy, p.ReviewedAt, p.ReviewNotes,
	))
	if isUniqueViolation(err) {
		// uq_payment_per_bill_active: the bill already has an active payment.
		return nil, ErrDuplicatePayment
	}
	if err != nil {
		return nil, fmt.Errorf("insert payment: %w", err)
	}
	return out, nil
}

func (r *paymentRepository) MarkVerified(ctx context.Context, tx pgx.Tx, id, ownerID, reviewerID, reviewNotes string, paymentDate, reviewedAt time.Time) error {
	const q = `
		UPDATE payments
		SET status = 'verified',
			payment_date = $3,
			reviewed_by = $4,
			reviewed_at = $5,
			review_notes = $6,
			updated_at = now()
		WHERE id = $1 AND owner_id = $2 AND status = 'pending_review'`

	tag, err := tx.Exec(ctx, q, id, ownerID, paymentDate, reviewerID, reviewedAt, nullableText(reviewNotes))
	if err != nil {
		return fmt.Errorf("mark payment verified: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *paymentRepository) MarkRejected(ctx context.Context, id, ownerID, reviewerID, reason, reviewNotes string, reviewedAt time.Time) error {
	const q = `
		UPDATE payments
		SET status = 'rejected',
			review_reason = $3,
			review_notes = $4,
			reviewed_by = $5,
			reviewed_at = $6,
			updated_at = now()
		WHERE id = $1 AND owner_id = $2 AND status = 'pending_review'`

	tag, err := r.pool.Exec(ctx, q, id, ownerID, reason, nullableText(reviewNotes), reviewerID, reviewedAt)
	if err != nil {
		return fmt.Errorf("mark payment rejected: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *paymentRepository) TouchPending(ctx context.Context, tx pgx.Tx, id, ownerID, paymentMethod string, notes *string) error {
	const q = `
		UPDATE payments
		SET payment_method = $3, notes = $4, updated_at = now()
		WHERE id = $1 AND owner_id = $2 AND status = 'pending_review'`

	tag, err := tx.Exec(ctx, q, id, ownerID, paymentMethod, notes)
	if err != nil {
		return fmt.Errorf("touch pending payment: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *paymentRepository) MarkBillPaid(ctx context.Context, tx pgx.Tx, billID, ownerID string, paidAt time.Time) error {
	const q = `
		UPDATE bills
		SET status = 'paid', paid_at = $3, updated_at = now()
		WHERE id = $1 AND owner_id = $2 AND deleted_at IS NULL`

	tag, err := tx.Exec(ctx, q, billID, ownerID, paidAt)
	if err != nil {
		return fmt.Errorf("mark bill paid: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *paymentRepository) AssignmentStatusForUpdate(ctx context.Context, tx pgx.Tx, assignmentID, ownerID string) (string, error) {
	const q = `
		SELECT status FROM room_assignments
		WHERE id = $1 AND owner_id = $2 AND deleted_at IS NULL
		FOR UPDATE`

	var status string
	err := tx.QueryRow(ctx, q, assignmentID, ownerID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("lock assignment: %w", err)
	}
	return status, nil
}

func (r *paymentRepository) ActivateAssignment(ctx context.Context, tx pgx.Tx, assignmentID, ownerID string) error {
	const q = `
		UPDATE room_assignments SET status = 'active', updated_at = now()
		WHERE id = $1 AND owner_id = $2 AND deleted_at IS NULL`
	return execExpectOne(ctx, tx, q, "activate assignment", assignmentID, ownerID)
}

func (r *paymentRepository) ActivateTenant(ctx context.Context, tx pgx.Tx, tenantID, ownerID string) error {
	const q = `
		UPDATE tenants SET status = 'active', updated_at = now()
		WHERE id = $1 AND owner_id = $2 AND deleted_at IS NULL`
	return execExpectOne(ctx, tx, q, "activate tenant", tenantID, ownerID)
}

func (r *paymentRepository) OccupyRoom(ctx context.Context, tx pgx.Tx, roomID, ownerID string) error {
	const q = `
		UPDATE rooms SET status = 'occupied', updated_at = now()
		WHERE id = $1 AND owner_id = $2 AND deleted_at IS NULL`
	return execExpectOne(ctx, tx, q, "occupy room", roomID, ownerID)
}

// execExpectOne runs an owner-scoped update that must touch exactly one row,
// returning ErrNotFound when nothing matched (wrong owner or soft-deleted).
func execExpectOne(ctx context.Context, tx pgx.Tx, q, op string, id, ownerID string) error {
	tag, err := tx.Exec(ctx, q, id, ownerID)
	if err != nil {
		return fmt.Errorf("%s: %w", op, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
