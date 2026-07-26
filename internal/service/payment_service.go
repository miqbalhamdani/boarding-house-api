package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/iqbal-hamdani/go-backend/internal/model"
	"github.com/iqbal-hamdani/go-backend/internal/repository"
	"github.com/iqbal-hamdani/go-backend/internal/storage"
)

// Domain errors for the payment flow. Handlers map these to HTTP responses; the
// repository's ErrDuplicatePayment is re-exported so the handler can branch on a
// single package's error set.
var (
	ErrInvalidPaymentDate    = errors.New("payment_date must be a valid RFC3339 timestamp")
	ErrInvalidPaymentMethod  = errors.New("payment_method is not supported")
	ErrBillAlreadyPaid       = errors.New("bill is already paid")
	ErrBillNotPayable        = errors.New("bill cannot be paid in its current status")
	ErrPaymentAmountMismatch = errors.New("payment amount must equal the bill amount")
	ErrDuplicatePayment      = repository.ErrDuplicatePayment

	ErrPaymentUnderReview    = errors.New("a payment proof for this bill is awaiting review; verify or reject it instead")
	ErrInvalidProofObjectKey = errors.New("proof_object_key is not a valid payment-proof upload for this caller")
	ErrProofObjectNotFound   = errors.New("uploaded proof file not found; upload it first via the presign endpoint")
	ErrPaymentNotPending     = errors.New("payment is not pending review")
	ErrRejectReasonRequired  = errors.New("reason is required")
)

// allowedPaymentMethods bounds the payment_method values accepted for a payment
// (see database-schema.md).
var allowedPaymentMethods = map[string]bool{
	"cash":            true,
	"bank_transfer":   true,
	"e_wallet":        true,
	"virtual_account": true,
	"credit_card":     true,
	"qris":            true,
	"other":           true,
}

// defaultTenantPaymentMethod is used when a tenant submits a proof without
// declaring how they paid. The scanner may read the real method off the receipt
// into the proof row; the payment keeps this placeholder until the owner verifies.
const defaultTenantPaymentMethod = "other"

// PaymentService implements the merged payment + payment-proof use cases.
//
// Both entry points converge on one payments row. What differs is only who is
// asking:
//
//   - An owner recording a payment is the authority on their own books, so the
//     payment is created `verified`: the bill is marked paid and a first payment
//     activates the tenancy, immediately. A proof file is optional — cash has no
//     receipt, and a transfer receipt that arrived out of band can be attached
//     for the record.
//   - A tenant submitting a proof is making a *claim*. The payment is created
//     `pending_review` and changes nothing about the bill until the owner
//     verifies it. Re-submitting replaces the proof on that same pending payment,
//     so a wrong screenshot is fixed by uploading the right one.
type PaymentService interface {
	// Owner
	Record(ctx context.Context, ownerID, reviewerID, billID string, in model.RecordPaymentInput) (*model.Payment, error)
	List(ctx context.Context, ownerID string, f model.ListPaymentsFilter) (*model.ListPaymentsResult, error)
	GetByID(ctx context.Context, id, ownerID string) (*model.Payment, error)
	Verify(ctx context.Context, ownerID, paymentID, reviewerID string, in model.VerifyPaymentInput) (*model.Payment, error)
	Reject(ctx context.Context, ownerID, paymentID, reviewerID string, in model.RejectPaymentInput) error

	// Tenant
	SubmitProof(ctx context.Context, tenantID, ownerID, billID string, in model.SubmitPaymentProofInput) (*model.Payment, error)
	GetForTenantBill(ctx context.Context, tenantID, ownerID, billID string) (*model.Payment, error)
}

type paymentService struct {
	repo       repository.PaymentRepository
	proofRepo  repository.PaymentProofRepository
	store      storage.Store
	presignTTL time.Duration
	now        func() time.Time
}

// NewPaymentService wires a PaymentService to its repositories and object store.
func NewPaymentService(
	repo repository.PaymentRepository,
	proofRepo repository.PaymentProofRepository,
	store storage.Store,
	presignTTL time.Duration,
) PaymentService {
	return &paymentService{
		repo:       repo,
		proofRepo:  proofRepo,
		store:      store,
		presignTTL: presignTTL,
		now:        time.Now,
	}
}

// List returns owner payments. An unset status is resolved to `verified` here, so
// a caller that does not ask for a status can never see pending claims counted as
// money — the review queue has to opt in with ?status=pending_review.
func (s *paymentService) List(ctx context.Context, ownerID string, f model.ListPaymentsFilter) (*model.ListPaymentsResult, error) {
	if f.Status == "" {
		f.Status = model.PaymentVerified
	}
	return s.repo.List(ctx, ownerID, f)
}

// GetByID returns a payment of any status, with its proof and a short-lived
// presigned view URL when one is attached.
func (s *paymentService) GetByID(ctx context.Context, id, ownerID string) (*model.Payment, error) {
	payment, err := s.repo.GetByID(ctx, id, ownerID)
	if err != nil {
		return nil, err
	}
	if err := s.attachProof(ctx, payment, ownerID); err != nil {
		return nil, err
	}
	return payment, nil
}

// Record records an owner-entered payment and, in the same transaction, flips the
// bill to paid and — when this is the first payment for a pending assignment —
// activates the tenant, assignment, and room (BR-006, BR-008, BR-028, BR-029).
func (s *paymentService) Record(ctx context.Context, ownerID, reviewerID, billID string, in model.RecordPaymentInput) (result *model.Payment, err error) {
	if !allowedPaymentMethods[in.PaymentMethod] {
		return nil, ErrInvalidPaymentMethod
	}

	paymentDate := s.now().UTC()
	if in.PaymentDate != "" {
		parsed, perr := time.Parse(time.RFC3339, in.PaymentDate)
		if perr != nil {
			return nil, ErrInvalidPaymentDate
		}
		paymentDate = parsed.UTC()
	}

	// An owner-presigned key carries no tenant segment, so it is validated against
	// the owner prefix. Both checks run before any DB write.
	if in.ProofObjectKey != "" {
		if err := validateOwnerProofObjectKey(in.ProofObjectKey, ownerID); err != nil {
			return nil, err
		}
		if err := s.statProofObject(ctx, in.ProofObjectKey); err != nil {
			return nil, err
		}
	}

	tx, err := s.repo.BeginTx(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Lock the bill so the amount/status checks and the paid transition are
	// race-safe against a concurrent payment attempt on the same bill.
	bill, err := s.repo.BillForUpdate(ctx, tx, billID, ownerID)
	if err != nil {
		return nil, err
	}
	if err := payableBill(bill); err != nil {
		return nil, err
	}

	// BR-019 / BR-031: a bill must be paid in full; the amount must match exactly.
	if in.Amount != bill.Amount {
		return nil, ErrPaymentAmountMismatch
	}

	// A tenant claim already sitting on this bill is not silently overwritten:
	// recording over it would discard the tenant's proof and leave the claim
	// stranded forever. The owner is told to resolve it through review instead.
	if err := s.assertNoActivePayment(ctx, tx, bill.ID, ownerID); err != nil {
		return nil, err
	}

	recordedAt := s.now().UTC()
	payment, err := s.repo.InsertPayment(ctx, tx, model.Payment{
		OwnerID:         ownerID,
		BillID:          bill.ID,
		TenantID:        bill.TenantID,
		RoomID:          bill.RoomID,
		Amount:          in.Amount,
		PaymentDate:     paymentDate,
		PaymentMethod:   in.PaymentMethod,
		PaymentSource:   "manual",
		ReferenceNumber: optional(in.ReferenceNumber),
		Notes:           optional(in.Notes),
		// The owner recording the payment *is* the review, so the provenance is
		// stamped now rather than left blank.
		Status:     model.PaymentVerified,
		ReviewedBy: &reviewerID,
		ReviewedAt: &recordedAt,
	})
	if err != nil {
		return nil, err
	}

	// Payment and proof land in one transaction, so there is no window in which a
	// payment exists with a proof that never got written.
	if in.ProofObjectKey != "" {
		proof, perr := s.proofRepo.Insert(ctx, tx, model.PaymentProof{
			PaymentID:      payment.ID,
			ProofObjectKey: in.ProofObjectKey,
			SubmitterNotes: optional(in.Notes),
		})
		if perr != nil {
			return nil, perr
		}
		payment.Proof = proof
	}

	if err = s.repo.MarkBillPaid(ctx, tx, bill.ID, ownerID, paymentDate); err != nil {
		return nil, err
	}
	if err = s.activateOnFirstPayment(ctx, tx, bill, ownerID); err != nil {
		return nil, err
	}

	if err = tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit payment: %w", err)
	}
	return payment, nil
}

// SubmitProof records a tenant's claim that they paid a bill outside the
// application. It creates a pending_review payment and never touches the bill:
// a screenshot is a claim, not a confirmation.
//
// Re-submitting for the same bill replaces the proof on the existing pending
// payment (and resets the AI verdict), which is how a tenant corrects a wrong
// upload — there is no separate cancel step.
func (s *paymentService) SubmitProof(ctx context.Context, tenantID, ownerID, billID string, in model.SubmitPaymentProofInput) (result *model.Payment, err error) {
	method := in.PaymentMethod
	if method == "" {
		method = defaultTenantPaymentMethod
	}
	if !allowedPaymentMethods[method] {
		return nil, ErrInvalidPaymentMethod
	}

	// The key must sit under this tenant's token-derived prefix — the isolation
	// guarantee against referencing another tenant's (or owner's) object.
	if err := validateTenantProofObjectKey(in.ProofObjectKey, ownerID, tenantID); err != nil {
		return nil, err
	}
	if err := s.statProofObject(ctx, in.ProofObjectKey); err != nil {
		return nil, err
	}

	tx, err := s.repo.BeginTx(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	bill, err := s.repo.BillForUpdate(ctx, tx, billID, ownerID)
	if err != nil {
		return nil, err
	}
	// The bill lock is owner-scoped; this is the tenant half of the isolation
	// check. Another tenant's bill is indistinguishable from a missing one.
	if bill.TenantID != tenantID {
		return nil, repository.ErrNotFound
	}
	if err := payableBill(bill); err != nil {
		return nil, err
	}

	notes := optional(in.Notes)

	existing, err := s.repo.ActivePaymentForBillForUpdate(ctx, tx, bill.ID, ownerID)
	switch {
	case err == nil && existing.Status == model.PaymentVerified:
		// Defensive: a verified payment should already have flipped the bill to
		// paid, which payableBill would have caught.
		return nil, ErrBillAlreadyPaid
	case err == nil:
		// Replace the proof on the tenant's own pending claim.
		if existing.TenantID != tenantID {
			return nil, repository.ErrNotFound
		}
		proof, perr := s.proofRepo.Replace(ctx, tx, existing.ID, in.ProofObjectKey, notes)
		if perr != nil {
			return nil, perr
		}
		if perr := s.repo.TouchPending(ctx, tx, existing.ID, ownerID, method, notes); perr != nil {
			return nil, perr
		}
		existing.PaymentMethod = method
		existing.Notes = notes
		existing.Proof = proof
		if perr := tx.Commit(ctx); perr != nil {
			return nil, fmt.Errorf("commit payment proof replacement: %w", perr)
		}
		return existing, nil
	case !errors.Is(err, repository.ErrNotFound):
		return nil, err
	}

	// No active payment yet: create the claim. The amount is the bill amount, not
	// a tenant-declared figure — partial payment is not allowed (BR-019), so the
	// only legal amount is already known, and the AI verdict gets to compare the
	// receipt against something authoritative instead of against tenant input.
	payment, err := s.repo.InsertPayment(ctx, tx, model.Payment{
		OwnerID:       ownerID,
		BillID:        bill.ID,
		TenantID:      tenantID,
		RoomID:        bill.RoomID,
		Amount:        bill.Amount,
		PaymentDate:   s.now().UTC(),
		PaymentMethod: method,
		PaymentSource: "manual",
		Notes:         notes,
		Status:        model.PaymentPendingReview,
	})
	if err != nil {
		return nil, err
	}

	proof, err := s.proofRepo.Insert(ctx, tx, model.PaymentProof{
		PaymentID:      payment.ID,
		ProofObjectKey: in.ProofObjectKey,
		SubmitterNotes: notes,
	})
	if err != nil {
		return nil, err
	}
	payment.Proof = proof

	if err = tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit payment proof: %w", err)
	}
	return payment, nil
}

// GetForTenantBill returns the latest payment for one of the tenant's own bills,
// whatever its status, so the portal can show "under review" / "rejected because…".
func (s *paymentService) GetForTenantBill(ctx context.Context, tenantID, ownerID, billID string) (*model.Payment, error) {
	payment, err := s.repo.GetLatestForBill(ctx, billID, tenantID, ownerID)
	if err != nil {
		return nil, err
	}
	if err := s.attachProof(ctx, payment, ownerID); err != nil {
		return nil, err
	}
	return payment, nil
}

// Verify accepts a pending payment in one transaction: it flips the payment to
// verified, marks the bill paid, and — for a first payment on a pending
// assignment — activates the tenancy.
//
// When the AI read a transfer date off the receipt, that date becomes the
// payment's payment_date: the money moved when the receipt says it did, not when
// the owner got around to clicking verify.
func (s *paymentService) Verify(ctx context.Context, ownerID, paymentID, reviewerID string, in model.VerifyPaymentInput) (result *model.Payment, err error) {
	proof, err := s.proofRepo.GetForPayment(ctx, paymentID, ownerID)
	if err != nil && !errors.Is(err, repository.ErrNotFound) {
		return nil, err
	}

	tx, err := s.repo.BeginTx(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	payment, err := s.repo.PaymentForUpdate(ctx, tx, paymentID, ownerID)
	if err != nil {
		return nil, err
	}
	if payment.Status != model.PaymentPendingReview {
		return nil, ErrPaymentNotPending
	}

	bill, err := s.repo.BillForUpdate(ctx, tx, payment.BillID, ownerID)
	if err != nil {
		return nil, err
	}
	if err := payableBill(bill); err != nil {
		return nil, err
	}
	// Defensive re-check: the bill amount could have changed since the claim.
	if payment.Amount != bill.Amount {
		return nil, ErrPaymentAmountMismatch
	}

	reviewedAt := s.now().UTC()
	paymentDate := payment.PaymentDate
	if proof != nil && proof.ExtractedTransferDate != nil {
		paymentDate = proof.ExtractedTransferDate.UTC()
	}

	if err = s.repo.MarkVerified(ctx, tx, payment.ID, ownerID, reviewerID, in.ReviewNotes, paymentDate, reviewedAt); err != nil {
		// 0 rows despite the locked pending check means a concurrent review won.
		if errors.Is(err, repository.ErrNotFound) {
			return nil, ErrPaymentNotPending
		}
		return nil, err
	}
	if err = s.repo.MarkBillPaid(ctx, tx, bill.ID, ownerID, reviewedAt); err != nil {
		return nil, err
	}
	if err = s.activateOnFirstPayment(ctx, tx, bill, ownerID); err != nil {
		return nil, err
	}

	if err = tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit payment verification: %w", err)
	}

	payment.Status = model.PaymentVerified
	payment.PaymentDate = paymentDate
	payment.ReviewedBy = &reviewerID
	payment.ReviewedAt = &reviewedAt
	payment.ReviewNotes = optional(in.ReviewNotes)
	payment.Proof = proof
	return payment, nil
}

// Reject marks a pending payment rejected with a required reason. No bill status
// changes, and the rejected row deliberately stops occupying the
// one-active-payment-per-bill slot so the tenant can submit a corrected proof.
func (s *paymentService) Reject(ctx context.Context, ownerID, paymentID, reviewerID string, in model.RejectPaymentInput) error {
	if in.Reason == "" {
		return ErrRejectReasonRequired
	}

	payment, err := s.repo.GetByID(ctx, paymentID, ownerID)
	if err != nil {
		return err
	}
	if payment.Status != model.PaymentPendingReview {
		return ErrPaymentNotPending
	}

	if err := s.repo.MarkRejected(ctx, paymentID, ownerID, reviewerID, in.Reason, in.ReviewNotes, s.now().UTC()); err != nil {
		// 0 rows despite the check above means a concurrent review won the race.
		if errors.Is(err, repository.ErrNotFound) {
			return ErrPaymentNotPending
		}
		return err
	}
	return nil
}

// payableBill rejects the two bill states no payment may target. Unpaid, overdue,
// and gateway_pending bills are all payable: an owner recording a cash payment or
// a tenant uploading a transfer receipt is exactly how a stalled gateway checkout
// gets settled.
func payableBill(bill *model.Bill) error {
	switch bill.Status {
	case "paid":
		return ErrBillAlreadyPaid
	case "cancelled":
		return ErrBillNotPayable
	}
	return nil
}

// assertNoActivePayment turns an existing active payment into the right domain
// error for the owner-record path.
func (s *paymentService) assertNoActivePayment(ctx context.Context, tx pgx.Tx, billID, ownerID string) error {
	existing, err := s.repo.ActivePaymentForBillForUpdate(ctx, tx, billID, ownerID)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return nil
	case err != nil:
		return err
	case existing.Status == model.PaymentVerified:
		return ErrBillAlreadyPaid
	default:
		return ErrPaymentUnderReview
	}
}

// activateOnFirstPayment activates the tenancy when the bill being paid belongs
// to an assignment still waiting on its first payment. Subsequent monthly
// payments leave an already-active assignment untouched.
func (s *paymentService) activateOnFirstPayment(ctx context.Context, tx pgx.Tx, bill *model.Bill, ownerID string) error {
	assignmentStatus, err := s.repo.AssignmentStatusForUpdate(ctx, tx, bill.RoomAssignmentID, ownerID)
	if err != nil {
		return err
	}
	if assignmentStatus != "pending_payment" {
		return nil
	}
	if err := s.repo.ActivateAssignment(ctx, tx, bill.RoomAssignmentID, ownerID); err != nil {
		return err
	}
	if err := s.repo.ActivateTenant(ctx, tx, bill.TenantID, ownerID); err != nil {
		return err
	}
	return s.repo.OccupyRoom(ctx, tx, bill.RoomID, ownerID)
}

// statProofObject confirms the object exists and respects the size/type limits
// the presigned POST policy already enforced (defense in depth against
// out-of-band uploads). It runs before any DB write.
func (s *paymentService) statProofObject(ctx context.Context, key string) error {
	info, err := s.store.Stat(ctx, key)
	if err != nil {
		if errors.Is(err, storage.ErrObjectNotFound) {
			return ErrProofObjectNotFound
		}
		return fmt.Errorf("stat proof object: %w", err)
	}
	switch {
	case info.Size == 0:
		return storage.ErrEmptyFile
	case info.Size > storage.MaxProofFileSize:
		return storage.ErrFileTooLarge
	case !storage.AllowedContentType(info.ContentType):
		return storage.ErrUnsupportedContentType
	}
	return nil
}

// attachProof loads the payment's proof, if any, and populates a short-lived
// presigned view URL. The presigned URL is never logged.
func (s *paymentService) attachProof(ctx context.Context, payment *model.Payment, ownerID string) error {
	proof, err := s.proofRepo.GetForPayment(ctx, payment.ID, ownerID)
	if errors.Is(err, repository.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	url, err := s.store.PresignGet(ctx, proof.ProofObjectKey, s.presignTTL)
	if err != nil {
		return fmt.Errorf("presign proof url: %w", err)
	}
	proof.ProofViewURL = url
	payment.Proof = proof
	return nil
}

// optional returns a pointer to s, or nil when s is empty, so empty optional
// text columns persist as NULL rather than "".
func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
