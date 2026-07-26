package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/iqbal-hamdani/go-backend/internal/model"
	"github.com/iqbal-hamdani/go-backend/internal/proofscan"
	"github.com/iqbal-hamdani/go-backend/internal/repository"
)

// fakeProofRepo is an in-memory PaymentProofRepository that hands out a fixed set
// of claims once and records what the worker wrote back.
type fakeProofRepo struct {
	claims     []model.ProofScanClaim
	claimed    bool
	claimLimit int
	claimMax   int

	target    *model.ProofScanTarget
	targetErr error

	outcomes map[string]model.ProofScanOutcome
}

func newFakeProofRepo(claims ...model.ProofScanClaim) *fakeProofRepo {
	return &fakeProofRepo{
		claims: claims,
		target: &model.ProofScanTarget{
			ExpectedAmount:     2000000,
			BillingPeriodStart: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
			DueDate:            time.Date(2026, 7, 10, 0, 0, 0, 0, time.UTC),
		},
		outcomes: map[string]model.ProofScanOutcome{},
	}
}

func (f *fakeProofRepo) ClaimPending(_ context.Context, limit, maxAttempts int) ([]model.ProofScanClaim, error) {
	f.claimLimit, f.claimMax = limit, maxAttempts
	if f.claimed {
		return nil, nil
	}
	f.claimed = true
	return f.claims, nil
}

func (f *fakeProofRepo) ScanTarget(context.Context, string) (*model.ProofScanTarget, error) {
	return f.target, f.targetErr
}

func (f *fakeProofRepo) RecordOutcome(_ context.Context, proofID string, o model.ProofScanOutcome, _ time.Time) error {
	f.outcomes[proofID] = o
	return nil
}

func (f *fakeProofRepo) Insert(context.Context, pgx.Tx, model.PaymentProof) (*model.PaymentProof, error) {
	return nil, nil
}

func (f *fakeProofRepo) Replace(context.Context, pgx.Tx, string, string, *string) (*model.PaymentProof, error) {
	return nil, nil
}

func (f *fakeProofRepo) GetForPayment(context.Context, string, string) (*model.PaymentProof, error) {
	return nil, repository.ErrNotFound
}

// fakeScanner returns a canned result or error.
type fakeScanner struct {
	result *proofscan.Result
	err    error
	calls  []string
}

func (f *fakeScanner) Name() string { return "fake" }

func (f *fakeScanner) Scan(_ context.Context, objectKey string) (*proofscan.Result, error) {
	f.calls = append(f.calls, objectKey)
	return f.result, f.err
}

func claim(id string) model.ProofScanClaim {
	return model.ProofScanClaim{
		ProofID: id, PaymentID: "payment-" + id,
		ProofObjectKey: "payment-proofs/owners/owner-1/tenants/tenant-1/" + id + ".jpg",
		Attempts:       1,
	}
}

func newWorker(repo *fakeProofRepo, scanner proofscan.Scanner) *ProofScanWorker {
	w := NewProofScanWorker(repo, scanner, time.Second, 5, 3)
	w.now = func() time.Time { return time.Date(2026, 7, 20, 9, 0, 0, 0, time.UTC) }
	return w
}

func intPtr(v int) *int              { return &v }
func timePtr(v time.Time) *time.Time { return &v }

func TestRunOnce_ScansClaimedProofAndRecordsVerdict(t *testing.T) {
	repo := newFakeProofRepo(claim("a"))
	scanner := &fakeScanner{result: &proofscan.Result{
		Amount:       intPtr(2000000),
		TransferDate: timePtr(time.Date(2026, 7, 8, 10, 0, 0, 0, time.UTC)),
	}}
	w := newWorker(repo, scanner)

	if err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(scanner.calls) != 1 || scanner.calls[0] != claim("a").ProofObjectKey {
		t.Fatalf("scanner should be handed the claimed key, got %v", scanner.calls)
	}
	out, ok := repo.outcomes["a"]
	if !ok {
		t.Fatal("an outcome should have been recorded")
	}
	if out.AIStatus != model.ProofScanDone || *out.AIRecommendation != model.ProofRecommendationOK {
		t.Fatalf("unexpected outcome: %+v", out)
	}
	if repo.claimMax != 3 {
		t.Fatalf("the attempt cap should reach the claim query, got %d", repo.claimMax)
	}
}

func TestRunOnce_IncompleteScanFailsClosed(t *testing.T) {
	repo := newFakeProofRepo(claim("a"))
	w := newWorker(repo, &fakeScanner{err: proofscan.ErrIncomplete})

	if err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	out := repo.outcomes["a"]
	if out.AIStatus != model.ProofScanFailed || *out.AIRecommendation != model.ProofRecommendationNotOK {
		t.Fatalf("an unreadable proof must land failed/not_ok, got %+v", out)
	}
}

func TestRunOnce_ScannerErrorFailsClosed(t *testing.T) {
	repo := newFakeProofRepo(claim("a"))
	w := newWorker(repo, &fakeScanner{err: errors.New("model timeout")})

	if err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("a scan failure must not fail the batch: %v", err)
	}
	if repo.outcomes["a"].AIStatus != model.ProofScanFailed {
		t.Fatalf("want failed, got %+v", repo.outcomes["a"])
	}
}

func TestRunOnce_NoopScannerLeavesEverythingForManualReview(t *testing.T) {
	// The default configuration must never produce an 'ok' the owner might trust.
	repo := newFakeProofRepo(claim("a"))
	w := newWorker(repo, proofscan.NoopScanner{})

	if err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	out := repo.outcomes["a"]
	if out.AIStatus != model.ProofScanFailed || *out.AIRecommendation != model.ProofRecommendationNotOK {
		t.Fatalf("noop scanner must fail closed, got %+v", out)
	}
}

func TestRunOnce_OneBadProofDoesNotStopTheBatch(t *testing.T) {
	repo := newFakeProofRepo(claim("a"), claim("b"))
	w := newWorker(repo, &fakeScanner{err: proofscan.ErrIncomplete})

	if err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(repo.outcomes) != 2 {
		t.Fatalf("every claimed proof should get an outcome, got %d", len(repo.outcomes))
	}
}

func TestRunOnce_MissingPaymentRecordsNothing(t *testing.T) {
	// The proof's payment vanished: there is nothing meaningful to write back.
	repo := newFakeProofRepo(claim("a"))
	repo.targetErr = repository.ErrNotFound
	w := newWorker(repo, &fakeScanner{})

	if err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(repo.outcomes) != 0 {
		t.Fatalf("no outcome should be written, got %+v", repo.outcomes)
	}
}

func TestRunOnce_NeverDecidesTheReview(t *testing.T) {
	// The worker's whole contract: it writes a recommendation, never a decision.
	// Its repository has no way to touch payments.status, so this asserts the
	// interface itself stays that narrow.
	repo := newFakeProofRepo(claim("a"))
	w := newWorker(repo, &fakeScanner{result: &proofscan.Result{
		Amount:       intPtr(2000000),
		TransferDate: timePtr(time.Date(2026, 7, 8, 10, 0, 0, 0, time.UTC)),
	}})

	if err := w.RunOnce(context.Background()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var _ repository.PaymentProofRepository = repo
	if _, isPaymentRepo := any(repo).(repository.PaymentRepository); isPaymentRepo {
		t.Fatal("the scan worker must not be able to reach payment lifecycle writes")
	}
}

func TestRun_StopsOnContextCancel(t *testing.T) {
	repo := newFakeProofRepo()
	w := NewProofScanWorker(repo, proofscan.NoopScanner{}, 10*time.Millisecond, 5, 3)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not stop on context cancellation")
	}
}

var _ repository.PaymentProofRepository = (*fakeProofRepo)(nil)
var _ proofscan.Scanner = (*fakeScanner)(nil)
