// Package proofscan defines the boundary between the application and whatever
// reads a payment receipt image.
//
// The split is deliberate: a Scanner only *extracts* what it can see on the
// receipt. It never decides whether the proof is acceptable. That judgement
// (does the amount match the bill, is the transfer date plausible) is computed
// from the extracted facts against authoritative data in
// service.DeriveProofVerdict, so the decision rule is deterministic, unit
// testable without a model, and identical no matter which scanner produced the
// facts.
package proofscan

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// ErrIncomplete means the scan ran but could not read the two fields every
// receipt must yield: the amount and the transfer date. Everything else on
// Result is best-effort, because plenty of real receipts omit a reference number
// or a sender bank.
var ErrIncomplete = errors.New("proof scan could not extract amount and transfer date")

// Result is what a Scanner read off the receipt. Every field is a pointer so
// "not present on the receipt" is distinguishable from a zero value.
type Result struct {
	Amount             *int
	TransferDate       *time.Time
	PaymentMethod      *string
	SenderName         *string
	SenderBank         *string
	DestinationAccount *string
	ReferenceNumber    *string
	// Notes is free-text the scanner wants the reviewing owner to see, e.g. what
	// it was unsure about.
	Notes string
}

// Scanner extracts the fields of a payment receipt stored in the object store.
type Scanner interface {
	// Scan reads the object at objectKey and returns what it could extract. It
	// returns ErrIncomplete when the amount or transfer date could not be read.
	Scan(ctx context.Context, objectKey string) (*Result, error)
	// Name identifies the implementation in logs.
	Name() string
}

// NoopScanner is the default implementation, used until a real model is wired in.
//
// It fails closed: every proof it touches ends up ai_status='failed' with a
// 'not_ok' recommendation, so the owner still reviews the receipt by hand. The
// alternative — defaulting to 'ok' — would train owners to click through a
// verdict that means nothing.
type NoopScanner struct{}

// Name implements Scanner.
func (NoopScanner) Name() string { return "noop" }

// Scan implements Scanner by declining to extract anything.
func (NoopScanner) Scan(context.Context, string) (*Result, error) {
	return nil, ErrIncomplete
}

// Registered implementation names for PROOF_SCANNER.
const (
	ScannerNoop   = "noop"
	ScannerPaddle = "paddle"
)

// Deps carries what real scanner implementations need. The noop scanner
// ignores it.
type Deps struct {
	// Objects fetches proof image bytes from the object store.
	Objects ObjectGetter
	// PaddleURL is the base URL of the PaddleOCR sidecar (ocr-service/).
	PaddleURL string
}

// New returns the Scanner named by kind.
//
// Unknown names and incomplete configuration fall back to the no-op scanner
// rather than failing startup: a mistyped PROOF_SCANNER should degrade to
// manual review, not take the API down. Adding a real implementation means
// adding a case here — nothing else changes, because the verdict is derived
// outside the scanner.
func New(kind string, deps Deps) Scanner {
	switch kind {
	case ScannerPaddle:
		if deps.PaddleURL == "" || deps.Objects == nil {
			slog.Warn("PROOF_SCANNER=paddle needs PADDLE_OCR_URL and object storage, falling back to manual review")
			return NoopScanner{}
		}
		return NewPaddleScanner(deps.Objects, deps.PaddleURL)
	case ScannerNoop, "":
		return NoopScanner{}
	default:
		slog.Warn("unknown PROOF_SCANNER, falling back to manual review", "requested", kind)
		return NoopScanner{}
	}
}
