package service

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/iqbal-hamdani/go-backend/internal/model"
	"github.com/iqbal-hamdani/go-backend/internal/repository"
	"github.com/iqbal-hamdani/go-backend/internal/storage"
)

// stubPaymentRepo is an in-memory PaymentRepository. It models the locked bill,
// any existing active payment, and the assignment status; records which
// activation updates the service issued; and can simulate the
// uq_payment_per_bill_active guard.
type stubPaymentRepo struct {
	bill       *model.Bill
	billErr    error
	assignment string // status returned by AssignmentStatusForUpdate

	// active is the payment already occupying the bill's active slot, if any.
	active *model.Payment

	insertErr error
	inserted  *model.Payment

	billPaidAt   *time.Time
	billPaid     bool
	activatedA   bool
	activatedT   bool
	occupiedRoom bool

	forUpdate    *model.Payment
	forUpdateErr error

	verified       bool
	verifiedDate   time.Time
	verifiedBy     string
	verifyErr      error
	rejected       bool
	rejectedReason string
	rejectErr      error
	touched        bool

	listResult *model.ListPaymentsResult
	listOwner  string
	listFilter model.ListPaymentsFilter
	getResult  *model.Payment
	getErr     error
	latest     *model.Payment
	latestErr  error
}

func (s *stubPaymentRepo) List(_ context.Context, ownerID string, f model.ListPaymentsFilter) (*model.ListPaymentsResult, error) {
	s.listOwner = ownerID
	s.listFilter = f
	return s.listResult, nil
}

func (s *stubPaymentRepo) GetByID(_ context.Context, _, _ string) (*model.Payment, error) {
	return s.getResult, s.getErr
}

func (s *stubPaymentRepo) GetLatestForBill(_ context.Context, _, _, _ string) (*model.Payment, error) {
	return s.latest, s.latestErr
}

func (s *stubPaymentRepo) BeginTx(context.Context) (pgx.Tx, error) { return fakeTx{}, nil }

func (s *stubPaymentRepo) BillForUpdate(_ context.Context, _ pgx.Tx, _, _ string) (*model.Bill, error) {
	if s.billErr != nil {
		return nil, s.billErr
	}
	return s.bill, nil
}

func (s *stubPaymentRepo) ActivePaymentForBillForUpdate(_ context.Context, _ pgx.Tx, _, _ string) (*model.Payment, error) {
	if s.active == nil {
		return nil, repository.ErrNotFound
	}
	return s.active, nil
}

func (s *stubPaymentRepo) PaymentForUpdate(_ context.Context, _ pgx.Tx, _, _ string) (*model.Payment, error) {
	if s.forUpdateErr != nil {
		return nil, s.forUpdateErr
	}
	return s.forUpdate, nil
}

func (s *stubPaymentRepo) InsertPayment(_ context.Context, _ pgx.Tx, p model.Payment) (*model.Payment, error) {
	if s.insertErr != nil {
		return nil, s.insertErr
	}
	p.ID = "payment-1"
	s.inserted = &p
	return &p, nil
}

func (s *stubPaymentRepo) MarkVerified(_ context.Context, _ pgx.Tx, _, _, reviewerID, _ string, paymentDate, _ time.Time) error {
	if s.verifyErr != nil {
		return s.verifyErr
	}
	s.verified = true
	s.verifiedBy = reviewerID
	s.verifiedDate = paymentDate
	return nil
}

func (s *stubPaymentRepo) MarkRejected(_ context.Context, _, _, _, reason, _ string, _ time.Time) error {
	if s.rejectErr != nil {
		return s.rejectErr
	}
	s.rejected = true
	s.rejectedReason = reason
	return nil
}

func (s *stubPaymentRepo) TouchPending(_ context.Context, _ pgx.Tx, _, _, _ string, _ *string) error {
	s.touched = true
	return nil
}

func (s *stubPaymentRepo) MarkBillPaid(_ context.Context, _ pgx.Tx, _, _ string, paidAt time.Time) error {
	s.billPaid = true
	s.billPaidAt = &paidAt
	return nil
}

func (s *stubPaymentRepo) AssignmentStatusForUpdate(_ context.Context, _ pgx.Tx, _, _ string) (string, error) {
	return s.assignment, nil
}

func (s *stubPaymentRepo) ActivateAssignment(_ context.Context, _ pgx.Tx, _, _ string) error {
	s.activatedA = true
	return nil
}

func (s *stubPaymentRepo) ActivateTenant(_ context.Context, _ pgx.Tx, _, _ string) error {
	s.activatedT = true
	return nil
}

func (s *stubPaymentRepo) OccupyRoom(_ context.Context, _ pgx.Tx, _, _ string) error {
	s.occupiedRoom = true
	return nil
}

// stubProofRepo is an in-memory PaymentProofRepository.
type stubProofRepo struct {
	inserted  *model.PaymentProof
	insertErr error
	replaced  bool
	replaceIn string
	get       *model.PaymentProof
	getErr    error
}

func (s *stubProofRepo) Insert(_ context.Context, _ pgx.Tx, p model.PaymentProof) (*model.PaymentProof, error) {
	if s.insertErr != nil {
		return nil, s.insertErr
	}
	p.ID = "proof-1"
	p.AIStatus = model.ProofScanPending
	s.inserted = &p
	return &p, nil
}

func (s *stubProofRepo) Replace(_ context.Context, _ pgx.Tx, paymentID, objectKey string, notes *string) (*model.PaymentProof, error) {
	s.replaced = true
	s.replaceIn = objectKey
	return &model.PaymentProof{
		ID: "proof-1", PaymentID: paymentID, ProofObjectKey: objectKey,
		SubmitterNotes: notes, AIStatus: model.ProofScanPending,
	}, nil
}

func (s *stubProofRepo) GetForPayment(_ context.Context, _, _ string) (*model.PaymentProof, error) {
	if s.get == nil && s.getErr == nil {
		return nil, repository.ErrNotFound
	}
	return s.get, s.getErr
}

func (s *stubProofRepo) ClaimPending(context.Context, int, int) ([]model.ProofScanClaim, error) {
	return nil, nil
}

func (s *stubProofRepo) ScanTarget(context.Context, string) (*model.ProofScanTarget, error) {
	return nil, repository.ErrNotFound
}

func (s *stubProofRepo) RecordOutcome(context.Context, string, model.ProofScanOutcome, time.Time) error {
	return nil
}

// stubStore is the in-memory storage.Store shared by the payment and upload
// service tests. Stat drives the proof-object checks, PresignGet returns a
// recognizable fake URL, and the presignPost* fields record what the upload
// service asked the store to sign.
type stubStore struct {
	info    *storage.ObjectInfo
	statErr error
	statKey string

	presignPostKey     string
	presignPostCT      string
	presignPostMaxSize int64
	presignPostTTL     time.Duration
	presignPostErr     error
}

func (s *stubStore) Stat(_ context.Context, key string) (*storage.ObjectInfo, error) {
	s.statKey = key
	if s.statErr != nil {
		return nil, s.statErr
	}
	if s.info != nil {
		return s.info, nil
	}
	return &storage.ObjectInfo{Size: 1024, ContentType: "image/jpeg"}, nil
}

func (s *stubStore) PresignGet(_ context.Context, key string, _ time.Duration) (string, error) {
	return "https://signed.example/" + key, nil
}

func (s *stubStore) PresignPost(_ context.Context, key, contentType string, maxSize int64, ttl time.Duration) (string, map[string]string, error) {
	s.presignPostKey = key
	s.presignPostCT = contentType
	s.presignPostMaxSize = maxSize
	s.presignPostTTL = ttl
	if s.presignPostErr != nil {
		return "", nil, s.presignPostErr
	}
	return "https://upload.example/bucket", map[string]string{"key": key}, nil
}

func (s *stubStore) Put(context.Context, string, io.Reader, int64, string) error { return nil }
func (s *stubStore) Remove(context.Context, string) error                        { return nil }

const (
	testOwnerID  = "owner-1"
	testTenantID = "tenant-1"
	tenantKey    = "payment-proofs/owners/owner-1/tenants/tenant-1/proof.jpg"
	ownerKey     = "payment-proofs/owners/owner-1/receipt.jpg"
)

func unpaidBill() *model.Bill {
	return &model.Bill{
		ID:                 "bill-1",
		OwnerID:            testOwnerID,
		TenantID:           testTenantID,
		RoomID:             "room-1",
		RoomAssignmentID:   "assign-1",
		Amount:             2000000,
		Status:             "unpaid",
		BillingPeriodStart: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
	}
}

func newSvc(repo *stubPaymentRepo, proofs *stubProofRepo, store *stubStore) *paymentService {
	if proofs == nil {
		proofs = &stubProofRepo{}
	}
	if store == nil {
		store = &stubStore{}
	}
	return &paymentService{
		repo: repo, proofRepo: proofs, store: store,
		presignTTL: 15 * time.Minute,
		now:        func() time.Time { return time.Date(2026, 7, 20, 9, 0, 0, 0, time.UTC) },
	}
}

func ownerInput() model.RecordPaymentInput {
	return model.RecordPaymentInput{
		Amount:        2000000,
		PaymentMethod: "bank_transfer",
		PaymentDate:   "2026-07-10T10:00:00Z",
	}
}

// ---------------------------------------------------------------------------
// Owner record path
// ---------------------------------------------------------------------------

func TestRecord_Success_VerifiesAndActivatesPendingTenancy(t *testing.T) {
	// An owner recording a payment is trusted: the payment is verified on
	// creation, the bill becomes paid (BR-029), and a first payment activates the
	// tenant/assignment/room (BR-006, BR-008).
	repo := &stubPaymentRepo{bill: unpaidBill(), assignment: "pending_payment"}
	svc := newSvc(repo, nil, nil)

	p, err := svc.Record(context.Background(), testOwnerID, "user-9", "bill-1", ownerInput())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if p.Status != model.PaymentVerified {
		t.Fatalf("owner-recorded payment must be verified, got %q", p.Status)
	}
	if p.PaymentSource != "manual" || p.Amount != 2000000 {
		t.Fatalf("unexpected payment: %+v", p)
	}
	if p.OwnerID != testOwnerID || p.TenantID != testTenantID || p.RoomID != "room-1" || p.BillID != "bill-1" {
		t.Fatalf("payment linkage must derive from the bill, got: %+v", p)
	}
	if p.ReviewedBy == nil || *p.ReviewedBy != "user-9" {
		t.Fatalf("recording owner should be stamped as reviewer, got %+v", p.ReviewedBy)
	}
	if !repo.billPaid {
		t.Fatal("bill should be marked paid")
	}
	if !repo.activatedA || !repo.activatedT || !repo.occupiedRoom {
		t.Fatalf("first payment must activate assignment/tenant/room: %+v", repo)
	}
	if repo.billPaidAt == nil || !repo.billPaidAt.Equal(time.Date(2026, 7, 10, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("paid_at should equal payment_date, got %v", repo.billPaidAt)
	}
}

func TestRecord_ActiveAssignmentNotReactivated(t *testing.T) {
	repo := &stubPaymentRepo{bill: unpaidBill(), assignment: "active"}
	svc := newSvc(repo, nil, nil)

	if _, err := svc.Record(context.Background(), testOwnerID, "user-9", "bill-1", ownerInput()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !repo.billPaid {
		t.Fatal("bill should be marked paid")
	}
	if repo.activatedA || repo.activatedT || repo.occupiedRoom {
		t.Fatalf("active assignment must not be re-activated: %+v", repo)
	}
}

func TestRecord_CashPaymentNeedsNoProof(t *testing.T) {
	// The cash case: no proof_object_key, so no object is stated and no proof row
	// is written, but the payment is still verified.
	repo := &stubPaymentRepo{bill: unpaidBill(), assignment: "active"}
	proofs := &stubProofRepo{}
	store := &stubStore{}
	svc := newSvc(repo, proofs, store)

	in := ownerInput()
	in.PaymentMethod = "cash"
	p, err := svc.Record(context.Background(), testOwnerID, "user-9", "bill-1", in)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if p.Status != model.PaymentVerified || p.Proof != nil {
		t.Fatalf("cash payment should be verified with no proof, got %+v", p)
	}
	if proofs.inserted != nil {
		t.Fatal("no proof row should be written without a proof key")
	}
	if store.statKey != "" {
		t.Fatalf("object store should not be consulted, stated %q", store.statKey)
	}
}

func TestRecord_WithProof_AttachesProofAndStaysVerified(t *testing.T) {
	repo := &stubPaymentRepo{bill: unpaidBill(), assignment: "active"}
	proofs := &stubProofRepo{}
	svc := newSvc(repo, proofs, nil)

	in := ownerInput()
	in.ProofObjectKey = ownerKey
	p, err := svc.Record(context.Background(), testOwnerID, "user-9", "bill-1", in)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if p.Status != model.PaymentVerified {
		t.Fatalf("owner is the authority: a proof must not downgrade to pending, got %q", p.Status)
	}
	if proofs.inserted == nil || proofs.inserted.ProofObjectKey != ownerKey {
		t.Fatalf("proof should be written with the owner key, got %+v", proofs.inserted)
	}
	if proofs.inserted.AIStatus != model.ProofScanPending {
		t.Fatalf("new proof must be queued for scanning, got %q", proofs.inserted.AIStatus)
	}
	if !repo.billPaid {
		t.Fatal("bill should still be marked paid")
	}
}

func TestRecord_RejectsTenantScopedProofKey(t *testing.T) {
	// An owner-presigned key has no tenant segment; a tenant-scoped key must not
	// be accepted here even though it shares the owner prefix.
	repo := &stubPaymentRepo{bill: unpaidBill(), assignment: "active"}
	svc := newSvc(repo, nil, nil)

	in := ownerInput()
	in.ProofObjectKey = tenantKey
	if _, err := svc.Record(context.Background(), testOwnerID, "user-9", "bill-1", in); !errors.Is(err, ErrInvalidProofObjectKey) {
		t.Fatalf("want ErrInvalidProofObjectKey, got %v", err)
	}
	if repo.inserted != nil {
		t.Fatal("no payment should be written when the proof key is rejected")
	}
}

func TestRecord_RejectsOtherOwnersProofKey(t *testing.T) {
	repo := &stubPaymentRepo{bill: unpaidBill(), assignment: "active"}
	svc := newSvc(repo, nil, nil)

	in := ownerInput()
	in.ProofObjectKey = "payment-proofs/owners/owner-2/receipt.jpg"
	if _, err := svc.Record(context.Background(), testOwnerID, "user-9", "bill-1", in); !errors.Is(err, ErrInvalidProofObjectKey) {
		t.Fatalf("cross-owner key must be rejected, got %v", err)
	}
}

func TestRecord_RejectsMissingProofObject(t *testing.T) {
	repo := &stubPaymentRepo{bill: unpaidBill(), assignment: "active"}
	svc := newSvc(repo, nil, &stubStore{statErr: storage.ErrObjectNotFound})

	in := ownerInput()
	in.ProofObjectKey = ownerKey
	if _, err := svc.Record(context.Background(), testOwnerID, "user-9", "bill-1", in); !errors.Is(err, ErrProofObjectNotFound) {
		t.Fatalf("want ErrProofObjectNotFound, got %v", err)
	}
}

func TestRecord_PartialAmountRejected(t *testing.T) {
	// BR-019: partial payment is not allowed.
	repo := &stubPaymentRepo{bill: unpaidBill(), assignment: "pending_payment"}
	svc := newSvc(repo, nil, nil)

	in := ownerInput()
	in.Amount = 1000000 // less than the 2,000,000 bill
	if _, err := svc.Record(context.Background(), testOwnerID, "user-9", "bill-1", in); !errors.Is(err, ErrPaymentAmountMismatch) {
		t.Fatalf("want ErrPaymentAmountMismatch, got %v", err)
	}
	if repo.inserted != nil || repo.billPaid {
		t.Fatal("no payment should be recorded on amount mismatch")
	}
}

func TestRecord_OverpaymentRejected(t *testing.T) {
	repo := &stubPaymentRepo{bill: unpaidBill(), assignment: "pending_payment"}
	svc := newSvc(repo, nil, nil)

	in := ownerInput()
	in.Amount = 3000000
	if _, err := svc.Record(context.Background(), testOwnerID, "user-9", "bill-1", in); !errors.Is(err, ErrPaymentAmountMismatch) {
		t.Fatalf("want ErrPaymentAmountMismatch, got %v", err)
	}
}

func TestRecord_AlreadyPaidRejected(t *testing.T) {
	bill := unpaidBill()
	bill.Status = "paid"
	repo := &stubPaymentRepo{bill: bill}
	svc := newSvc(repo, nil, nil)

	if _, err := svc.Record(context.Background(), testOwnerID, "user-9", "bill-1", ownerInput()); !errors.Is(err, ErrBillAlreadyPaid) {
		t.Fatalf("want ErrBillAlreadyPaid, got %v", err)
	}
	if repo.inserted != nil {
		t.Fatal("no payment should be recorded for an already-paid bill")
	}
}

func TestRecord_CancelledBillRejected(t *testing.T) {
	bill := unpaidBill()
	bill.Status = "cancelled"
	repo := &stubPaymentRepo{bill: bill}
	svc := newSvc(repo, nil, nil)

	if _, err := svc.Record(context.Background(), testOwnerID, "user-9", "bill-1", ownerInput()); !errors.Is(err, ErrBillNotPayable) {
		t.Fatalf("want ErrBillNotPayable, got %v", err)
	}
}

func TestRecord_PendingTenantClaimBlocksOwnerRecord(t *testing.T) {
	// Recording over a tenant's pending claim would discard their proof and strand
	// the claim, so the owner is told to resolve it through review instead.
	repo := &stubPaymentRepo{
		bill:       unpaidBill(),
		assignment: "active",
		active:     &model.Payment{ID: "payment-0", Status: model.PaymentPendingReview},
	}
	svc := newSvc(repo, nil, nil)

	if _, err := svc.Record(context.Background(), testOwnerID, "user-9", "bill-1", ownerInput()); !errors.Is(err, ErrPaymentUnderReview) {
		t.Fatalf("want ErrPaymentUnderReview, got %v", err)
	}
	if repo.inserted != nil || repo.billPaid {
		t.Fatal("nothing should be written while a claim is under review")
	}
}

func TestRecord_DuplicatePaymentRejected(t *testing.T) {
	// BR-030: uq_payment_per_bill_active rejects a second active payment even when
	// a concurrent caller passed the status check first.
	repo := &stubPaymentRepo{bill: unpaidBill(), assignment: "active", insertErr: repository.ErrDuplicatePayment}
	svc := newSvc(repo, nil, nil)

	if _, err := svc.Record(context.Background(), testOwnerID, "user-9", "bill-1", ownerInput()); !errors.Is(err, ErrDuplicatePayment) {
		t.Fatalf("want ErrDuplicatePayment, got %v", err)
	}
}

func TestRecord_InvalidPaymentMethodRejected(t *testing.T) {
	repo := &stubPaymentRepo{bill: unpaidBill()}
	svc := newSvc(repo, nil, nil)

	in := ownerInput()
	in.PaymentMethod = "bitcoin"
	if _, err := svc.Record(context.Background(), testOwnerID, "user-9", "bill-1", in); !errors.Is(err, ErrInvalidPaymentMethod) {
		t.Fatalf("want ErrInvalidPaymentMethod, got %v", err)
	}
}

func TestRecord_InvalidPaymentDateRejected(t *testing.T) {
	repo := &stubPaymentRepo{bill: unpaidBill()}
	svc := newSvc(repo, nil, nil)

	in := ownerInput()
	in.PaymentDate = "10-07-2026"
	if _, err := svc.Record(context.Background(), testOwnerID, "user-9", "bill-1", in); !errors.Is(err, ErrInvalidPaymentDate) {
		t.Fatalf("want ErrInvalidPaymentDate, got %v", err)
	}
}

func TestRecord_DefaultsPaymentDateToNow(t *testing.T) {
	repo := &stubPaymentRepo{bill: unpaidBill(), assignment: "active"}
	svc := newSvc(repo, nil, nil)

	in := ownerInput()
	in.PaymentDate = ""
	p, err := svc.Record(context.Background(), testOwnerID, "user-9", "bill-1", in)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !p.PaymentDate.Equal(time.Date(2026, 7, 20, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("payment_date should default to now, got %v", p.PaymentDate)
	}
}

func TestRecord_BillNotFound(t *testing.T) {
	repo := &stubPaymentRepo{billErr: repository.ErrNotFound}
	svc := newSvc(repo, nil, nil)

	if _, err := svc.Record(context.Background(), testOwnerID, "user-9", "bill-1", ownerInput()); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

// ---------------------------------------------------------------------------
// Tenant proof submission
// ---------------------------------------------------------------------------

func tenantInput() model.SubmitPaymentProofInput {
	return model.SubmitPaymentProofInput{ProofObjectKey: tenantKey, PaymentMethod: "bank_transfer"}
}

func TestSubmitProof_CreatesPendingClaimAndLeavesBillAlone(t *testing.T) {
	// A screenshot is a claim, not a confirmation: nothing about the bill or the
	// tenancy may change until the owner verifies it.
	repo := &stubPaymentRepo{bill: unpaidBill(), assignment: "pending_payment"}
	proofs := &stubProofRepo{}
	svc := newSvc(repo, proofs, nil)

	p, err := svc.SubmitProof(context.Background(), testTenantID, testOwnerID, "bill-1", tenantInput())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if p.Status != model.PaymentPendingReview {
		t.Fatalf("tenant submission must be pending_review, got %q", p.Status)
	}
	if repo.billPaid {
		t.Fatal("a tenant claim must never mark the bill paid")
	}
	if repo.activatedA || repo.activatedT || repo.occupiedRoom {
		t.Fatal("a tenant claim must never activate the tenancy")
	}
	if p.Amount != 2000000 {
		t.Fatalf("claim amount must come from the bill, got %d", p.Amount)
	}
	if p.ReviewedBy != nil || p.ReviewedAt != nil {
		t.Fatalf("an unreviewed claim must carry no reviewer, got %+v", p)
	}
	if proofs.inserted == nil || proofs.inserted.ProofObjectKey != tenantKey {
		t.Fatalf("proof should be written with the tenant key, got %+v", proofs.inserted)
	}
}

func TestSubmitProof_DefaultsPaymentMethod(t *testing.T) {
	repo := &stubPaymentRepo{bill: unpaidBill(), assignment: "active"}
	svc := newSvc(repo, nil, nil)

	in := tenantInput()
	in.PaymentMethod = ""
	p, err := svc.SubmitProof(context.Background(), testTenantID, testOwnerID, "bill-1", in)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if p.PaymentMethod != defaultTenantPaymentMethod {
		t.Fatalf("want %q, got %q", defaultTenantPaymentMethod, p.PaymentMethod)
	}
}

func TestSubmitProof_ResubmitReplacesExistingProof(t *testing.T) {
	// This is how a tenant fixes a wrong upload: no cancel step, no second claim.
	existing := &model.Payment{
		ID: "payment-0", OwnerID: testOwnerID, TenantID: testTenantID,
		BillID: "bill-1", Status: model.PaymentPendingReview,
	}
	repo := &stubPaymentRepo{bill: unpaidBill(), assignment: "active", active: existing}
	proofs := &stubProofRepo{}
	svc := newSvc(repo, proofs, nil)

	in := tenantInput()
	in.ProofObjectKey = "payment-proofs/owners/owner-1/tenants/tenant-1/corrected.png"
	p, err := svc.SubmitProof(context.Background(), testTenantID, testOwnerID, "bill-1", in)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if p.ID != "payment-0" {
		t.Fatalf("re-submission must reuse the pending payment, got %q", p.ID)
	}
	if repo.inserted != nil {
		t.Fatal("re-submission must not create a second payment")
	}
	if !proofs.replaced || proofs.replaceIn != in.ProofObjectKey {
		t.Fatalf("proof should be replaced with the new key, got %+v", proofs)
	}
	if !repo.touched {
		t.Fatal("the pending payment's mutable fields should be refreshed")
	}
	if p.Proof == nil || p.Proof.AIStatus != model.ProofScanPending {
		t.Fatalf("replacing the proof must requeue the scan, got %+v", p.Proof)
	}
}

func TestSubmitProof_RejectsOtherTenantsProofKey(t *testing.T) {
	repo := &stubPaymentRepo{bill: unpaidBill()}
	svc := newSvc(repo, nil, nil)

	in := tenantInput()
	in.ProofObjectKey = "payment-proofs/owners/owner-1/tenants/tenant-2/proof.jpg"
	if _, err := svc.SubmitProof(context.Background(), testTenantID, testOwnerID, "bill-1", in); !errors.Is(err, ErrInvalidProofObjectKey) {
		t.Fatalf("cross-tenant key must be rejected, got %v", err)
	}
	if repo.inserted != nil {
		t.Fatal("nothing should be written when the proof key is rejected")
	}
}

func TestSubmitProof_RejectsMalformedProofKeys(t *testing.T) {
	// Traversal, extra segments, wrong folder, and disallowed extensions are all
	// rejected by the same single-segment rule.
	keys := []string{
		"payment-proofs/owners/owner-1/tenants/tenant-1/../../secret.jpg",
		"payment-proofs/owners/owner-1/tenants/tenant-1/nested/proof.jpg",
		"room-photos/owners/owner-1/tenants/tenant-1/proof.jpg",
		"payment-proofs/owners/owner-1/tenants/tenant-1/proof.svg",
		"payment-proofs/owners/owner-1/tenants/tenant-1/proof",
		"payment-proofs/owners/owner-1/tenants/tenant-1/.jpg",
		"",
	}
	for _, key := range keys {
		repo := &stubPaymentRepo{bill: unpaidBill()}
		svc := newSvc(repo, nil, nil)
		in := tenantInput()
		in.ProofObjectKey = key
		if _, err := svc.SubmitProof(context.Background(), testTenantID, testOwnerID, "bill-1", in); !errors.Is(err, ErrInvalidProofObjectKey) {
			t.Fatalf("key %q: want ErrInvalidProofObjectKey, got %v", key, err)
		}
	}
}

func TestSubmitProof_RejectsBadStoredObject(t *testing.T) {
	// Defense in depth: the presigned POST policy pinned type and size, but the
	// stored object is re-checked before any DB write.
	cases := []struct {
		name string
		info *storage.ObjectInfo
		want error
	}{
		{"empty", &storage.ObjectInfo{Size: 0, ContentType: "image/jpeg"}, storage.ErrEmptyFile},
		{"too large", &storage.ObjectInfo{Size: storage.MaxProofFileSize + 1, ContentType: "image/jpeg"}, storage.ErrFileTooLarge},
		{"bad type", &storage.ObjectInfo{Size: 10, ContentType: "application/pdf"}, storage.ErrUnsupportedContentType},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := &stubPaymentRepo{bill: unpaidBill()}
			svc := newSvc(repo, nil, &stubStore{info: tc.info})
			if _, err := svc.SubmitProof(context.Background(), testTenantID, testOwnerID, "bill-1", tenantInput()); !errors.Is(err, tc.want) {
				t.Fatalf("want %v, got %v", tc.want, err)
			}
		})
	}
}

func TestSubmitProof_OtherTenantsBillIsNotFound(t *testing.T) {
	// The bill lock is owner-scoped; the tenant half of the isolation check must
	// make another tenant's bill indistinguishable from a missing one.
	bill := unpaidBill()
	bill.TenantID = "tenant-2"
	repo := &stubPaymentRepo{bill: bill}
	svc := newSvc(repo, nil, nil)

	if _, err := svc.SubmitProof(context.Background(), testTenantID, testOwnerID, "bill-1", tenantInput()); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if repo.inserted != nil {
		t.Fatal("nothing should be written for another tenant's bill")
	}
}

func TestSubmitProof_PaidBillRejected(t *testing.T) {
	bill := unpaidBill()
	bill.Status = "paid"
	repo := &stubPaymentRepo{bill: bill}
	svc := newSvc(repo, nil, nil)

	if _, err := svc.SubmitProof(context.Background(), testTenantID, testOwnerID, "bill-1", tenantInput()); !errors.Is(err, ErrBillAlreadyPaid) {
		t.Fatalf("want ErrBillAlreadyPaid, got %v", err)
	}
}

func TestSubmitProof_AfterRejectionCreatesFreshClaim(t *testing.T) {
	// A rejected payment does not occupy the active slot, so the tenant can submit
	// a corrected proof and a brand new pending payment is created.
	repo := &stubPaymentRepo{bill: unpaidBill(), assignment: "active", active: nil}
	proofs := &stubProofRepo{}
	svc := newSvc(repo, proofs, nil)

	p, err := svc.SubmitProof(context.Background(), testTenantID, testOwnerID, "bill-1", tenantInput())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if repo.inserted == nil || p.Status != model.PaymentPendingReview {
		t.Fatalf("a retry after rejection should create a new pending payment, got %+v", p)
	}
	if proofs.replaced {
		t.Fatal("a retry after rejection creates a proof, it does not replace one")
	}
}

// ---------------------------------------------------------------------------
// Owner review
// ---------------------------------------------------------------------------

func pendingPayment() *model.Payment {
	return &model.Payment{
		ID: "payment-1", OwnerID: testOwnerID, TenantID: testTenantID,
		BillID: "bill-1", Amount: 2000000, Status: model.PaymentPendingReview,
		PaymentDate: time.Date(2026, 7, 18, 0, 0, 0, 0, time.UTC),
	}
}

func TestVerify_MarksPaidAndActivates(t *testing.T) {
	repo := &stubPaymentRepo{bill: unpaidBill(), assignment: "pending_payment", forUpdate: pendingPayment()}
	svc := newSvc(repo, nil, nil)

	p, err := svc.Verify(context.Background(), testOwnerID, "payment-1", "user-9", model.VerifyPaymentInput{ReviewNotes: "checked"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !repo.verified || p.Status != model.PaymentVerified {
		t.Fatalf("payment should be verified, got %q", p.Status)
	}
	if repo.verifiedBy != "user-9" {
		t.Fatalf("reviewer should be stamped, got %q", repo.verifiedBy)
	}
	if !repo.billPaid {
		t.Fatal("verifying must mark the bill paid")
	}
	if !repo.activatedA || !repo.activatedT || !repo.occupiedRoom {
		t.Fatal("verifying a first payment must activate the tenancy")
	}
}

func TestVerify_UsesExtractedTransferDateAsPaymentDate(t *testing.T) {
	// The money moved when the receipt says it did, not when the owner clicked.
	transferred := time.Date(2026, 7, 15, 7, 30, 0, 0, time.UTC)
	repo := &stubPaymentRepo{bill: unpaidBill(), assignment: "active", forUpdate: pendingPayment()}
	proofs := &stubProofRepo{get: &model.PaymentProof{
		ID: "proof-1", PaymentID: "payment-1", ProofObjectKey: tenantKey,
		AIStatus: model.ProofScanDone, ExtractedTransferDate: &transferred,
	}}
	svc := newSvc(repo, proofs, nil)

	p, err := svc.Verify(context.Background(), testOwnerID, "payment-1", "user-9", model.VerifyPaymentInput{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !repo.verifiedDate.Equal(transferred) || !p.PaymentDate.Equal(transferred) {
		t.Fatalf("payment_date should come from the receipt, got %v", repo.verifiedDate)
	}
}

func TestVerify_NonPendingRejected(t *testing.T) {
	for _, status := range []string{model.PaymentVerified, model.PaymentRejected} {
		p := pendingPayment()
		p.Status = status
		repo := &stubPaymentRepo{bill: unpaidBill(), forUpdate: p}
		svc := newSvc(repo, nil, nil)

		if _, err := svc.Verify(context.Background(), testOwnerID, "payment-1", "user-9", model.VerifyPaymentInput{}); !errors.Is(err, ErrPaymentNotPending) {
			t.Fatalf("status %q: want ErrPaymentNotPending, got %v", status, err)
		}
		if repo.billPaid {
			t.Fatalf("status %q: bill must not be touched", status)
		}
	}
}

func TestVerify_AmountMismatchRejected(t *testing.T) {
	// The bill amount changed after the claim was made.
	bill := unpaidBill()
	bill.Amount = 2500000
	repo := &stubPaymentRepo{bill: bill, forUpdate: pendingPayment()}
	svc := newSvc(repo, nil, nil)

	if _, err := svc.Verify(context.Background(), testOwnerID, "payment-1", "user-9", model.VerifyPaymentInput{}); !errors.Is(err, ErrPaymentAmountMismatch) {
		t.Fatalf("want ErrPaymentAmountMismatch, got %v", err)
	}
}

func TestVerify_LostRaceReportsNotPending(t *testing.T) {
	repo := &stubPaymentRepo{
		bill: unpaidBill(), assignment: "active",
		forUpdate: pendingPayment(), verifyErr: repository.ErrNotFound,
	}
	svc := newSvc(repo, nil, nil)

	if _, err := svc.Verify(context.Background(), testOwnerID, "payment-1", "user-9", model.VerifyPaymentInput{}); !errors.Is(err, ErrPaymentNotPending) {
		t.Fatalf("want ErrPaymentNotPending, got %v", err)
	}
}

func TestVerify_CrossOwnerIsNotFound(t *testing.T) {
	repo := &stubPaymentRepo{bill: unpaidBill(), forUpdateErr: repository.ErrNotFound}
	svc := newSvc(repo, nil, nil)

	if _, err := svc.Verify(context.Background(), "owner-2", "payment-1", "user-9", model.VerifyPaymentInput{}); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestReject_RecordsReasonAndLeavesBillUnpaid(t *testing.T) {
	repo := &stubPaymentRepo{getResult: pendingPayment()}
	svc := newSvc(repo, nil, nil)

	err := svc.Reject(context.Background(), testOwnerID, "payment-1", "user-9",
		model.RejectPaymentInput{Reason: "incorrect_amount"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !repo.rejected || repo.rejectedReason != "incorrect_amount" {
		t.Fatalf("rejection reason should be recorded, got %+v", repo)
	}
	if repo.billPaid {
		t.Fatal("rejecting must not touch the bill")
	}
}

func TestReject_ReasonRequired(t *testing.T) {
	repo := &stubPaymentRepo{getResult: pendingPayment()}
	svc := newSvc(repo, nil, nil)

	if err := svc.Reject(context.Background(), testOwnerID, "payment-1", "user-9", model.RejectPaymentInput{}); !errors.Is(err, ErrRejectReasonRequired) {
		t.Fatalf("want ErrRejectReasonRequired, got %v", err)
	}
	if repo.rejected {
		t.Fatal("nothing should be written without a reason")
	}
}

func TestReject_NonPendingRejected(t *testing.T) {
	p := pendingPayment()
	p.Status = model.PaymentVerified
	repo := &stubPaymentRepo{getResult: p}
	svc := newSvc(repo, nil, nil)

	if err := svc.Reject(context.Background(), testOwnerID, "payment-1", "user-9", model.RejectPaymentInput{Reason: "other"}); !errors.Is(err, ErrPaymentNotPending) {
		t.Fatalf("want ErrPaymentNotPending, got %v", err)
	}
}

func TestReject_LostRaceReportsNotPending(t *testing.T) {
	repo := &stubPaymentRepo{getResult: pendingPayment(), rejectErr: repository.ErrNotFound}
	svc := newSvc(repo, nil, nil)

	if err := svc.Reject(context.Background(), testOwnerID, "payment-1", "user-9", model.RejectPaymentInput{Reason: "other"}); !errors.Is(err, ErrPaymentNotPending) {
		t.Fatalf("want ErrPaymentNotPending, got %v", err)
	}
}

// ---------------------------------------------------------------------------
// Reads
// ---------------------------------------------------------------------------

func TestPaymentList_DefaultsToVerifiedOnly(t *testing.T) {
	// The revenue guard: a caller that does not ask for a status must never see
	// pending claims counted as money.
	repo := &stubPaymentRepo{listResult: &model.ListPaymentsResult{Payments: []*model.Payment{}}}
	svc := newSvc(repo, nil, nil)

	if _, err := svc.List(context.Background(), "owner-42", model.ListPaymentsFilter{}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if repo.listOwner != "owner-42" {
		t.Fatalf("List used wrong owner_id: %q", repo.listOwner)
	}
	if repo.listFilter.Status != model.PaymentVerified {
		t.Fatalf("unset status must resolve to verified, got %q", repo.listFilter.Status)
	}
}

func TestPaymentList_HonorsExplicitStatus(t *testing.T) {
	repo := &stubPaymentRepo{listResult: &model.ListPaymentsResult{Payments: []*model.Payment{}}}
	svc := newSvc(repo, nil, nil)

	if _, err := svc.List(context.Background(), testOwnerID, model.ListPaymentsFilter{Status: model.PaymentPendingReview}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if repo.listFilter.Status != model.PaymentPendingReview {
		t.Fatalf("review queue must be able to opt in, got %q", repo.listFilter.Status)
	}
}

func TestGetByID_PresignsAttachedProof(t *testing.T) {
	repo := &stubPaymentRepo{getResult: pendingPayment()}
	proofs := &stubProofRepo{get: &model.PaymentProof{
		ID: "proof-1", PaymentID: "payment-1", ProofObjectKey: tenantKey,
	}}
	svc := newSvc(repo, proofs, nil)

	p, err := svc.GetByID(context.Background(), "payment-1", testOwnerID)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if p.Proof == nil || p.Proof.ProofViewURL != "https://signed.example/"+tenantKey {
		t.Fatalf("proof view URL should be presigned, got %+v", p.Proof)
	}
}

func TestGetForTenantBill_ReturnsClaimWithProof(t *testing.T) {
	// The portal reads this to show "under review" / "rejected because...", so it
	// must return the claim whatever its status.
	repo := &stubPaymentRepo{latest: pendingPayment()}
	proofs := &stubProofRepo{get: &model.PaymentProof{
		ID: "proof-1", PaymentID: "payment-1", ProofObjectKey: tenantKey,
		AIStatus: model.ProofScanPending,
	}}
	svc := newSvc(repo, proofs, nil)

	p, err := svc.GetForTenantBill(context.Background(), testTenantID, testOwnerID, "bill-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if p.Status != model.PaymentPendingReview {
		t.Fatalf("want the pending claim, got %q", p.Status)
	}
	if p.Proof == nil || p.Proof.ProofViewURL == "" {
		t.Fatalf("proof and its presigned URL should be attached, got %+v", p.Proof)
	}
}

func TestGetForTenantBill_NoPaymentIsNotFound(t *testing.T) {
	repo := &stubPaymentRepo{latestErr: repository.ErrNotFound}
	svc := newSvc(repo, nil, nil)

	if _, err := svc.GetForTenantBill(context.Background(), testTenantID, testOwnerID, "bill-1"); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestGetByID_NoProofIsNotAnError(t *testing.T) {
	repo := &stubPaymentRepo{getResult: pendingPayment()}
	svc := newSvc(repo, nil, nil)

	p, err := svc.GetByID(context.Background(), "payment-1", testOwnerID)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if p.Proof != nil {
		t.Fatalf("a cash payment has no proof, got %+v", p.Proof)
	}
}

// Ensure the stubs satisfy the repository interfaces.
var (
	_ repository.PaymentRepository      = (*stubPaymentRepo)(nil)
	_ repository.PaymentProofRepository = (*stubProofRepo)(nil)
	_ storage.Store                     = (*stubStore)(nil)
)
