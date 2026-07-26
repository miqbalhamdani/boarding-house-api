package service

import (
	"fmt"
	"strings"
	"time"

	"github.com/iqbal-hamdani/go-backend/internal/model"
	"github.com/iqbal-hamdani/go-backend/internal/proofscan"
)

// transferDateGrace is how far before the billing period a transfer may be dated
// and still count as valid. Tenants routinely pay a few days early, and some
// receipts show the initiation date rather than the settlement date.
const transferDateGrace = 7 * 24 * time.Hour

// DeriveProofVerdict turns extracted receipt facts into the owner-facing verdict.
//
// This is the whole decision rule, kept in one deterministic function rather than
// inside the scanner, so it can be reasoned about and tested without a model. The
// scanner supplies facts; this supplies judgement.
//
// A nil boolean means "could not be evaluated", which is deliberately different
// from false ("evaluated and failed"): the review UI shows an unevaluated check
// as unknown instead of as a problem, and an unevaluated check never on its own
// turns the recommendation to not_ok.
func DeriveProofVerdict(r *proofscan.Result, target *model.ProofScanTarget, now time.Time) model.ProofScanOutcome {
	out := model.ProofScanOutcome{
		AIStatus:           model.ProofScanDone,
		Amount:             r.Amount,
		TransferDate:       r.TransferDate,
		PaymentMethod:      r.PaymentMethod,
		SenderName:         r.SenderName,
		SenderBank:         r.SenderBank,
		DestinationAccount: r.DestinationAccount,
		ReferenceNumber:    r.ReferenceNumber,
	}

	var reasons []string

	// Amount: BR-019 allows only exact, full payment, so anything other than the
	// bill amount is a problem — under *and* over.
	if r.Amount != nil {
		match := *r.Amount == target.ExpectedAmount
		out.AmountMatches = &match
		if !match {
			reasons = append(reasons, fmt.Sprintf("receipt shows %d but the bill is %d", *r.Amount, target.ExpectedAmount))
		}
	}

	// Date: must not be in the future, and must not predate the billing period by
	// more than the grace window (a receipt from two months ago is very likely a
	// re-used screenshot for an earlier bill).
	if r.TransferDate != nil {
		earliest := target.BillingPeriodStart.Add(-transferDateGrace)
		valid := !r.TransferDate.After(now) && !r.TransferDate.Before(earliest)
		out.DateValid = &valid
		switch {
		case r.TransferDate.After(now):
			reasons = append(reasons, "transfer date is in the future")
		case r.TransferDate.Before(earliest):
			reasons = append(reasons, "transfer date predates this billing period")
		}
	}

	// Destination: intentionally left unevaluated. There is nowhere in the schema
	// that records the owner's payout account, so there is nothing authoritative
	// to compare the receipt's destination against. Guessing here would be worse
	// than admitting the gap: a correct-amount, correct-date transfer into the
	// *wrong* account would otherwise score ok.
	if r.DestinationAccount != nil {
		reasons = append(reasons, fmt.Sprintf("destination %q not checked: no payout account on record", *r.DestinationAccount))
	}

	// The recommendation is not_ok only when a check was actually evaluated and
	// failed. Unevaluated checks leave it at ok, with the reason spelled out in
	// the notes for the owner to weigh.
	recommendation := model.ProofRecommendationOK
	if isFalse(out.AmountMatches) || isFalse(out.DateValid) || isFalse(out.DestinationMatches) {
		recommendation = model.ProofRecommendationNotOK
	}
	out.AIRecommendation = &recommendation

	if r.Notes != "" {
		reasons = append(reasons, r.Notes)
	}
	if len(reasons) > 0 {
		notes := strings.Join(reasons, "; ")
		out.AINotes = &notes
	}
	return out
}

// FailedProofVerdict is the outcome recorded when a scan could not run or could
// not read the mandatory fields. It fails closed — not_ok, so the owner reviews
// the receipt by hand rather than trusting an absent verdict.
func FailedProofVerdict(reason string) model.ProofScanOutcome {
	recommendation := model.ProofRecommendationNotOK
	return model.ProofScanOutcome{
		AIStatus:         model.ProofScanFailed,
		AIRecommendation: &recommendation,
		AINotes:          &reason,
	}
}

func isFalse(b *bool) bool { return b != nil && !*b }
