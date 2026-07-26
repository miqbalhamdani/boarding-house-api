// Package worker holds the background loops that run alongside the HTTP server.
package worker

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/iqbal-hamdani/go-backend/internal/model"
	"github.com/iqbal-hamdani/go-backend/internal/proofscan"
	"github.com/iqbal-hamdani/go-backend/internal/repository"
	"github.com/iqbal-hamdani/go-backend/internal/service"
)

// scanTimeout bounds a single proof scan. A model call that hangs must not stall
// the whole queue.
const scanTimeout = 60 * time.Second

// ProofScanWorker reads payment proofs that have not been scanned yet, extracts
// their fields, and records the AI verdict.
//
// It deliberately never touches payments.status: a scan produces a recommendation
// for the owner, never a decision. Verification stays a human action.
//
// Claiming uses FOR UPDATE SKIP LOCKED, so running several API replicas is safe
// without leader election. The trade-offs that remain: scan throughput is coupled
// to the API process, there is no cross-replica rate limit on the model, and
// delivery is at-least-once (a crash after a scan but before the write-back
// re-scans that proof).
type ProofScanWorker struct {
	repo     repository.PaymentProofRepository
	scanner  proofscan.Scanner
	interval time.Duration
	batch    int
	// maxAttempts is the poison-pill backstop: a proof that keeps failing is left
	// alone after this many tries, with ai_status='failed' for the owner to review
	// by hand.
	maxAttempts int
	now         func() time.Time
}

// NewProofScanWorker constructs a ProofScanWorker.
func NewProofScanWorker(
	repo repository.PaymentProofRepository,
	scanner proofscan.Scanner,
	interval time.Duration,
	batch, maxAttempts int,
) *ProofScanWorker {
	return &ProofScanWorker{
		repo:        repo,
		scanner:     scanner,
		interval:    interval,
		batch:       batch,
		maxAttempts: maxAttempts,
		now:         time.Now,
	}
}

// Run polls until ctx is cancelled.
func (w *ProofScanWorker) Run(ctx context.Context) {
	slog.Info("proof scan worker started",
		"scanner", w.scanner.Name(), "interval", w.interval, "batch", w.batch)

	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			slog.Info("proof scan worker stopped")
			return
		case <-ticker.C:
			if err := w.RunOnce(ctx); err != nil {
				slog.Error("proof scan pass failed", "err", err)
			}
		}
	}
}

// RunOnce claims and processes one batch. Exported so it can be driven directly
// from a test without waiting on a ticker.
func (w *ProofScanWorker) RunOnce(ctx context.Context) error {
	claims, err := w.repo.ClaimPending(ctx, w.batch, w.maxAttempts)
	if err != nil {
		return err
	}
	for _, claim := range claims {
		w.process(ctx, claim)
	}
	return nil
}

// process scans one claimed proof and writes back the outcome. Errors are
// recorded on the row rather than returned: one unreadable receipt must not stop
// the batch.
func (w *ProofScanWorker) process(ctx context.Context, claim model.ProofScanClaim) {
	outcome, ok := w.evaluate(ctx, claim)
	if !ok {
		return
	}
	if err := w.repo.RecordOutcome(ctx, claim.ProofID, outcome, w.now().UTC()); err != nil {
		slog.Error("record proof scan outcome", "proof_id", claim.ProofID, "err", err)
	}
}

// evaluate produces the outcome for one claim. It reports false only when there is
// nothing worth writing back (the proof's payment vanished).
func (w *ProofScanWorker) evaluate(ctx context.Context, claim model.ProofScanClaim) (model.ProofScanOutcome, bool) {
	// The figures the receipt is judged against come from the payment and its
	// bill, never from the receipt itself.
	target, err := w.repo.ScanTarget(ctx, claim.PaymentID)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			slog.Warn("proof scan target missing", "proof_id", claim.ProofID, "payment_id", claim.PaymentID)
			return model.ProofScanOutcome{}, false
		}
		return service.FailedProofVerdict("could not load the bill this proof is checked against"), true
	}

	scanCtx, cancel := context.WithTimeout(ctx, scanTimeout)
	defer cancel()

	// The scan runs outside any DB transaction: it is network I/O against a model
	// provider and must never hold a row lock open.
	result, err := w.scanner.Scan(scanCtx, claim.ProofObjectKey)
	switch {
	case errors.Is(err, proofscan.ErrIncomplete):
		return service.FailedProofVerdict("could not read the amount and transfer date from this proof; please review it manually"), true
	case err != nil:
		slog.Error("proof scan failed", "proof_id", claim.ProofID, "attempt", claim.Attempts, "err", err)
		return service.FailedProofVerdict("automatic scan failed; please review this proof manually"), true
	}

	return service.DeriveProofVerdict(result, target, w.now().UTC()), true
}
