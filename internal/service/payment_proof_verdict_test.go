package service

import (
	"testing"
	"time"

	"github.com/iqbal-hamdani/go-backend/internal/model"
	"github.com/iqbal-hamdani/go-backend/internal/proofscan"
)

var (
	verdictNow    = time.Date(2026, 7, 20, 9, 0, 0, 0, time.UTC)
	verdictTarget = &model.ProofScanTarget{
		ExpectedAmount:     2000000,
		BillingPeriodStart: time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
		DueDate:            time.Date(2026, 7, 10, 0, 0, 0, 0, time.UTC),
	}
)

func intPtr(v int) *int              { return &v }
func timePtr(v time.Time) *time.Time { return &v }
func strPtr(v string) *string        { return &v }

func TestDeriveProofVerdict_MatchingProofIsOK(t *testing.T) {
	r := &proofscan.Result{
		Amount:       intPtr(2000000),
		TransferDate: timePtr(time.Date(2026, 7, 8, 10, 0, 0, 0, time.UTC)),
	}
	out := DeriveProofVerdict(r, verdictTarget, verdictNow)

	if out.AIStatus != model.ProofScanDone {
		t.Fatalf("want done, got %q", out.AIStatus)
	}
	if out.AIRecommendation == nil || *out.AIRecommendation != model.ProofRecommendationOK {
		t.Fatalf("want ok, got %v", out.AIRecommendation)
	}
	if out.AmountMatches == nil || !*out.AmountMatches {
		t.Fatalf("amount should match, got %v", out.AmountMatches)
	}
	if out.DateValid == nil || !*out.DateValid {
		t.Fatalf("date should be valid, got %v", out.DateValid)
	}
}

func TestDeriveProofVerdict_WrongAmountIsNotOK(t *testing.T) {
	// BR-019: over- and under-payment are both wrong, not just underpayment.
	for _, amount := range []int{1500000, 2500000} {
		r := &proofscan.Result{
			Amount:       intPtr(amount),
			TransferDate: timePtr(time.Date(2026, 7, 8, 10, 0, 0, 0, time.UTC)),
		}
		out := DeriveProofVerdict(r, verdictTarget, verdictNow)
		if *out.AIRecommendation != model.ProofRecommendationNotOK {
			t.Fatalf("amount %d: want not_ok", amount)
		}
		if out.AmountMatches == nil || *out.AmountMatches {
			t.Fatalf("amount %d: amount_matches should be false", amount)
		}
		if out.AINotes == nil {
			t.Fatalf("amount %d: the owner needs to be told why", amount)
		}
	}
}

func TestDeriveProofVerdict_FutureDateIsNotOK(t *testing.T) {
	r := &proofscan.Result{
		Amount:       intPtr(2000000),
		TransferDate: timePtr(verdictNow.Add(48 * time.Hour)),
	}
	out := DeriveProofVerdict(r, verdictTarget, verdictNow)
	if *out.AIRecommendation != model.ProofRecommendationNotOK {
		t.Fatal("a future transfer date must not pass")
	}
	if out.DateValid == nil || *out.DateValid {
		t.Fatalf("date_valid should be false, got %v", out.DateValid)
	}
}

func TestDeriveProofVerdict_StaleReceiptIsNotOK(t *testing.T) {
	// A receipt from well before this billing period is very likely a re-used
	// screenshot for an earlier bill.
	r := &proofscan.Result{
		Amount:       intPtr(2000000),
		TransferDate: timePtr(time.Date(2026, 5, 8, 10, 0, 0, 0, time.UTC)),
	}
	out := DeriveProofVerdict(r, verdictTarget, verdictNow)
	if *out.AIRecommendation != model.ProofRecommendationNotOK {
		t.Fatal("a receipt predating the billing period must not pass")
	}
}

func TestDeriveProofVerdict_EarlyPaymentWithinGraceIsOK(t *testing.T) {
	// Paying a few days before the period starts is normal behaviour.
	r := &proofscan.Result{
		Amount:       intPtr(2000000),
		TransferDate: timePtr(verdictTarget.BillingPeriodStart.Add(-3 * 24 * time.Hour)),
	}
	out := DeriveProofVerdict(r, verdictTarget, verdictNow)
	if *out.AIRecommendation != model.ProofRecommendationOK {
		t.Fatalf("early payment inside the grace window should pass, notes: %v", out.AINotes)
	}
}

func TestDeriveProofVerdict_UnevaluatedChecksStayNilAndDoNotFail(t *testing.T) {
	// A check that could not be evaluated is nil, not false, and on its own must
	// not turn the recommendation to not_ok.
	r := &proofscan.Result{Amount: intPtr(2000000)}
	out := DeriveProofVerdict(r, verdictTarget, verdictNow)

	if out.DateValid != nil {
		t.Fatalf("an unread date must stay nil, got %v", out.DateValid)
	}
	if out.DestinationMatches != nil {
		t.Fatalf("destination has no source of truth yet, must stay nil, got %v", out.DestinationMatches)
	}
	if *out.AIRecommendation != model.ProofRecommendationOK {
		t.Fatal("an unevaluated check alone must not fail the proof")
	}
}

func TestDeriveProofVerdict_DestinationIsFlaggedAsUnchecked(t *testing.T) {
	// There is no payout account on record, so a read destination is reported as
	// unchecked rather than silently treated as correct.
	r := &proofscan.Result{
		Amount:             intPtr(2000000),
		TransferDate:       timePtr(time.Date(2026, 7, 8, 10, 0, 0, 0, time.UTC)),
		DestinationAccount: strPtr("1234567890"),
	}
	out := DeriveProofVerdict(r, verdictTarget, verdictNow)
	if out.DestinationMatches != nil {
		t.Fatalf("destination cannot be evaluated, got %v", out.DestinationMatches)
	}
	if out.AINotes == nil {
		t.Fatal("the owner must be told the destination was not checked")
	}
}

func TestDeriveProofVerdict_CarriesExtractedFieldsThrough(t *testing.T) {
	r := &proofscan.Result{
		Amount:             intPtr(2000000),
		TransferDate:       timePtr(time.Date(2026, 7, 8, 10, 0, 0, 0, time.UTC)),
		PaymentMethod:      strPtr("bank_transfer"),
		SenderName:         strPtr("Budi Santoso"),
		SenderBank:         strPtr("BCA"),
		ReferenceNumber:    strPtr("TRX-00192"),
		DestinationAccount: strPtr("1234567890"),
	}
	out := DeriveProofVerdict(r, verdictTarget, verdictNow)

	if out.SenderName == nil || *out.SenderName != "Budi Santoso" ||
		out.SenderBank == nil || *out.SenderBank != "BCA" ||
		out.ReferenceNumber == nil || *out.ReferenceNumber != "TRX-00192" ||
		out.PaymentMethod == nil || *out.PaymentMethod != "bank_transfer" {
		t.Fatalf("extracted fields should be preserved verbatim: %+v", out)
	}
}

func TestFailedProofVerdict_FailsClosed(t *testing.T) {
	// A scan that could not run must never read as approval.
	out := FailedProofVerdict("scanner unavailable")
	if out.AIStatus != model.ProofScanFailed {
		t.Fatalf("want failed, got %q", out.AIStatus)
	}
	if out.AIRecommendation == nil || *out.AIRecommendation != model.ProofRecommendationNotOK {
		t.Fatalf("a failed scan must recommend not_ok, got %v", out.AIRecommendation)
	}
	if out.AINotes == nil || *out.AINotes != "scanner unavailable" {
		t.Fatalf("the reason should reach the owner, got %v", out.AINotes)
	}
}
