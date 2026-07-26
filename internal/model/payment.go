package model

import "time"

// Payment lifecycle statuses. A payment row is created the moment a payment is
// claimed; `status` decides whether it counts as money received.
//
// Only PaymentVerified marks the bill paid, activates a tenancy, or contributes
// to revenue. PaymentRejected rows are kept as an audit trail and deliberately
// do not block a corrected re-submission for the same bill.
const (
	PaymentPendingReview = "pending_review"
	PaymentVerified      = "verified"
	PaymentRejected      = "rejected"
)

// Payment is a payment against a single bill. Owner-recorded payments are
// verified on creation (the owner is the authority); tenant-submitted payments
// land in pending_review with a proof attached and only become verified when the
// owner reviews them.
//
// The MVP records full payments only; partial payments and refunds are out of
// scope (BR-019).
type Payment struct {
	ID                   string    `json:"id"`
	OwnerID              string    `json:"owner_id"`
	BillID               string    `json:"bill_id"`
	TenantID             string    `json:"tenant_id"`
	RoomID               string    `json:"room_id"`
	Amount               int       `json:"amount"`
	PaymentDate          time.Time `json:"payment_date"`
	PaymentMethod        string    `json:"payment_method"`
	PaymentSource        string    `json:"payment_source"`
	GatewayTransactionID *string   `json:"gateway_transaction_id,omitempty"`
	ReferenceNumber      *string   `json:"reference_number,omitempty"`
	Notes                *string   `json:"notes,omitempty"`

	// Lifecycle and owner review provenance.
	Status       string     `json:"status"`
	ReviewReason *string    `json:"review_reason,omitempty"`
	ReviewNotes  *string    `json:"review_notes,omitempty"`
	ReviewedBy   *string    `json:"reviewed_by,omitempty"`
	ReviewedAt   *time.Time `json:"reviewed_at,omitempty"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	// Denormalized fields joined on read for the owner list/detail views (zero on
	// insert), mirroring the Bill.TenantName/RoomNumber pattern.
	TenantName   string `json:"tenant_name,omitempty"`
	RoomNumber   string `json:"room_number,omitempty"`
	BillingMonth string `json:"billing_month,omitempty"`
	BillAmount   int    `json:"bill_amount,omitempty"`

	// Proof is populated on detail reads when the payment has an attached proof.
	Proof *PaymentProof `json:"proof,omitempty"`
}

// RecordPaymentInput is the body for POST /owner/bills/{bill_id}/payments.
//
// bill_id comes from the path and owner_id from the owner token; neither is ever
// accepted from the body. payment_date is optional and defaults to now.
// proof_object_key is optional: an owner recording a cash payment has no
// receipt, while an owner keying in a transfer receipt they received out of band
// can attach one. Either way the payment is verified immediately — the owner is
// the authority on their own books.
type RecordPaymentInput struct {
	Amount          int    `json:"amount"           binding:"required,min=1"`
	PaymentMethod   string `json:"payment_method"   binding:"required"`
	PaymentDate     string `json:"payment_date"     binding:"omitempty"`
	ReferenceNumber string `json:"reference_number" binding:"omitempty,max=150"`
	Notes           string `json:"notes"            binding:"omitempty"`
	ProofObjectKey  string `json:"proof_object_key" binding:"omitempty"`
}

// SubmitPaymentProofInput is the body for
// POST /tenant/bills/{bill_id}/payment-proofs.
//
// The tenant declares almost nothing: the proof file is uploaded beforehand via
// /tenant/uploads/presign and the body carries only its key. Amount and transfer
// date are read off the proof by the async scanner rather than typed in, so the
// AI verdict compares a machine reading against the authoritative bill amount
// instead of comparing two numbers the tenant supplied.
//
// payment_method is an optional hint; the scan may correct it on the proof row.
type SubmitPaymentProofInput struct {
	ProofObjectKey string `json:"proof_object_key" binding:"required"`
	PaymentMethod  string `json:"payment_method"   binding:"omitempty"`
	Notes          string `json:"notes"            binding:"omitempty"`
}

// VerifyPaymentInput is the body for POST /owner/payments/{payment_id}/verify.
type VerifyPaymentInput struct {
	ReviewNotes string `json:"review_notes" binding:"omitempty"`
}

// RejectPaymentInput is the body for POST /owner/payments/{payment_id}/reject.
// A reason is required so the tenant learns what to fix.
type RejectPaymentInput struct {
	Reason      string `json:"reason"       binding:"required,max=80"`
	ReviewNotes string `json:"review_notes" binding:"omitempty"`
}

// ListPaymentsFilter carries query params for GET /owner/payments.
//
// Status is the review-queue selector. An empty Status is resolved to
// PaymentVerified by the service, so a caller that does not ask for a status
// sees only real money — pending claims can never leak into a revenue list.
type ListPaymentsFilter struct {
	Status   string
	TenantID string
	Month    string // YYYY-MM, filters by payment_date month
	Page     int
	Limit    int
}

// ListPaymentsResult is the paginated payment list response.
type ListPaymentsResult struct {
	Payments []*Payment `json:"payments"`
	Total    int        `json:"total"`
	Page     int        `json:"page"`
	Limit    int        `json:"limit"`
}
