package model

import "time"

// AI scan states for a payment proof.
const (
	ProofScanPending = "pending"
	ProofScanDone    = "done"
	ProofScanFailed  = "failed"
)

// AI recommendations shown to the reviewing owner.
const (
	ProofRecommendationOK    = "ok"
	ProofRecommendationNotOK = "not_ok"
)

// PaymentProof is the transfer receipt attached to a payment, plus what an AI
// scan read out of it. It is a child of Payment: the owner, tenant, bill, and
// review state all live on the payment row and are never duplicated here.
//
// Every extracted field is a pointer because scanning is asynchronous — the row
// exists with everything nil until a worker picks it up.
type PaymentProof struct {
	ID        string `json:"id"`
	PaymentID string `json:"payment_id"`

	// ProofObjectKey holds the private object-store key. Never serialized:
	// viewers get a short-lived presigned URL (ProofViewURL) instead.
	ProofObjectKey string  `json:"-"`
	SubmitterNotes *string `json:"submitter_notes,omitempty"`

	// AI-extracted receipt fields. ExtractedAmount and ExtractedTransferDate are
	// the two a successful scan must produce; the rest are best-effort, because
	// not every receipt shows a sender bank or a reference number.
	ExtractedAmount             *int       `json:"extracted_amount,omitempty"`
	ExtractedTransferDate       *time.Time `json:"extracted_transfer_date,omitempty"`
	ExtractedPaymentMethod      *string    `json:"extracted_payment_method,omitempty"`
	ExtractedSenderName         *string    `json:"extracted_sender_name,omitempty"`
	ExtractedSenderBank         *string    `json:"extracted_sender_bank,omitempty"`
	ExtractedDestinationAccount *string    `json:"extracted_destination_account,omitempty"`
	ExtractedReferenceNumber    *string    `json:"extracted_reference_number,omitempty"`

	// AIRecommendation is the headline verdict ("ok" / "not_ok"). The three
	// booleans are the checks behind it, so the review screen can explain the
	// verdict. Each is nil when the check could not be evaluated at all, which is
	// deliberately distinct from false ("evaluated and failed").
	AIRecommendation     *string `json:"ai_recommendation,omitempty"`
	AIAmountMatches      *bool   `json:"ai_amount_matches,omitempty"`
	AIDateValid          *bool   `json:"ai_date_valid,omitempty"`
	AIDestinationMatches *bool   `json:"ai_destination_matches,omitempty"`
	AINotes              *string `json:"ai_notes,omitempty"`

	AIStatus    string     `json:"ai_status"`
	AIScannedAt *time.Time `json:"ai_scanned_at,omitempty"`
	AIAttempts  int        `json:"ai_attempts"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	// ProofViewURL is a short-lived presigned GET URL, populated only on detail
	// reads. It is never logged.
	ProofViewURL string `json:"proof_view_url,omitempty"`
}

// ProofScanTarget is the authoritative data an extracted proof is checked
// against. It comes from the payment and its bill, never from the proof itself —
// that is what makes the AI verdict meaningful rather than self-referential.
type ProofScanTarget struct {
	ExpectedAmount     int
	BillingPeriodStart time.Time
	DueDate            time.Time
}

// ProofScanClaim is one unit of work handed to the scan worker: the minimum a
// scan needs, without loading the whole proof row.
type ProofScanClaim struct {
	ProofID        string
	PaymentID      string
	ProofObjectKey string
	Attempts       int
}

// ProofScanOutcome is what the worker writes back after a scan attempt. On
// failure only AIStatus, AINotes, and AIRecommendation are set.
type ProofScanOutcome struct {
	AIStatus         string
	AIRecommendation *string
	AINotes          *string

	AmountMatches      *bool
	DateValid          *bool
	DestinationMatches *bool

	Amount             *int
	TransferDate       *time.Time
	PaymentMethod      *string
	SenderName         *string
	SenderBank         *string
	DestinationAccount *string
	ReferenceNumber    *string
}
