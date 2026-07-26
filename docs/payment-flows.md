# Payment Flows

How a payment gets recorded, claimed, and verified — and where the code lives.

Source: `internal/service/payment_service.go`,
`internal/service/payment_proof_verdict.go`, `internal/service/payment_proof_key.go`,
`internal/worker/proof_scan_worker.go`, `internal/proofscan/scanner.go`.
Related: [Module 06 — Payment Tracking](modules/06-payment-tracking.md),
[Module 10 — Payment Verification & Proof](modules/10-payment-verification.md),
[Module 11 — Uploads](modules/11-uploads.md), [File Upload](file-upload.md).

## One table, one code path

There used to be three manual-payment entry points writing to two tables. There is
now one lifecycle in `payments`, with `status` deciding whether a row counts.

| Endpoint | Actor | Resulting status | Marks bill paid? |
| --- | --- | --- | --- |
| `POST /owner/bills/{bill_id}/payments` | owner | `verified` | **yes**, immediately |
| `POST /tenant/bills/{bill_id}/payment-proofs` | tenant | `pending_review` | no |
| `POST /owner/payments/{payment_id}/verify` | owner | `verified` | **yes** |
| `POST /owner/payments/{payment_id}/reject` | owner | `rejected` | no |

The asymmetry is the whole design: an owner recording a payment is the authority on
their own books, so it lands verified. A tenant submitting a screenshot is making a
claim, so it lands pending. Only `verified` means money.

`proof_object_key` is optional on the owner path — cash has no receipt — and
required on the tenant path. Attaching a proof as an owner does **not** downgrade the
payment to review; it is stored for the record and queued for the AI scan.

## Owner records a payment

`paymentService.Record`:

```text
validate payment_method against the allow-list
parse payment_date (RFC3339) or default to now
if proof_object_key given:
    validate it sits directly under payment-proofs/owners/{token owner}/
      (one path segment, jpg|png|webp — a tenant-scoped key is rejected)
    stat the object: exists, non-empty, <= 5MB, allowed image type
BEGIN
  lock the bill FOR UPDATE (owner-scoped: another owner's bill is 404)
    reject if paid            -> 409 ErrBillAlreadyPaid
    reject if cancelled       -> 409 ErrBillNotPayable
  reject if amount != bill.amount -> 400 (BR-019: no partial, no over payment)
  lock any active payment for the bill FOR UPDATE
    if verified       -> 409 ErrBillAlreadyPaid
    if pending_review -> 409 ErrPaymentUnderReview
  INSERT payment: status='verified', reviewed_by = the recording owner-user
  if proof_object_key given: INSERT proof (same transaction)
  UPDATE bill: status='paid', paid_at = payment_date
  if assignment.status == 'pending_payment':
      activate assignment -> activate tenant -> occupy room   (BR-006, BR-008)
COMMIT
```

Tenant, room, and assignment IDs all come from the locked bill, never from the
request — owner isolation is enforced by the `owner_id = $2` predicate on the lock.

## Tenant submits a proof

`paymentService.SubmitProof`:

```text
resolve payment_method (optional hint, default 'other') and validate it
validate proof_object_key sits under
  payment-proofs/owners/{token owner}/tenants/{token tenant}/
stat the object (same checks as above)
BEGIN
  lock the bill FOR UPDATE (owner-scoped)
    reject unless bill.tenant_id == token tenant  -> 404  (the tenant half of isolation)
    reject if paid or cancelled                   -> 409
  lock any active payment for the bill FOR UPDATE
    verified        -> 409 ErrBillAlreadyPaid
    pending_review  -> REPLACE the proof (reset every ai_* field), refresh the
                       payment's method/notes, COMMIT, return that same payment
    none            -> INSERT pending_review payment (amount = bill.amount)
                       + INSERT proof, both in this transaction
COMMIT
```

Nothing about the bill or the tenancy changes. The amount is the bill amount, not a
tenant-declared figure: BR-019 makes it the only legal value, and it gives the AI
verdict something authoritative to compare the receipt against.

**Re-submission is the correction mechanism.** There is no cancel endpoint and no
`cancelled` status — a wrong screenshot is fixed by uploading the right one, which
replaces the proof in place and re-queues the scan.

## Async AI scan

`worker.ProofScanWorker` polls, claims, scans, and writes back:

```text
ClaimPending: SELECT ... WHERE ai_status='pending' AND ai_attempts < max
             ORDER BY created_at LIMIT n FOR UPDATE SKIP LOCKED
             then UPDATE ai_attempts + 1          -- committed BEFORE the scan
ScanTarget:  bill amount + billing period start   -- the authoritative figures
Scan:        outside any transaction, 60s timeout -- never hold a lock over network I/O
RecordOutcome: extracted_* + the three booleans + ai_recommendation + ai_status
```

The extract/judge split matters:

- `proofscan.Scanner` **only extracts** facts from the image, or returns
  `ErrIncomplete` when it cannot read the amount and transfer date.
- `service.DeriveProofVerdict` **only judges** — deterministic Go, no model, fully
  unit tested in `payment_proof_verdict_test.go`.

The worker cannot change `payments.status`; `PaymentProofRepository` does not expose
it. Verification stays a human action by construction, and
`TestRunOnce_NeverDecidesTheReview` pins that.

Everything fails closed: a scan error, timeout, or incomplete read lands
`ai_status='failed'` with `ai_recommendation='not_ok'`. The default
`PROOF_SCANNER=noop` puts every proof there.

## Owner verifies

`paymentService.Verify` — note this is now a single-row `UPDATE`, not an insert plus
a second table's update, so it cannot half-commit:

```text
read the proof (outside the tx) for its extracted transfer date
BEGIN
  lock the payment FOR UPDATE
    reject unless status == pending_review    -> 409 ErrPaymentNotPending
  lock the bill FOR UPDATE
    reject if paid or cancelled               -> 409
    reject if payment.amount != bill.amount   -> 400 (the bill changed since the claim)
  UPDATE payment SET status='verified', payment_date = extracted transfer date
      (or keep the submission time), reviewed_by, reviewed_at, review_notes
      WHERE status='pending_review'           -- 0 rows => a concurrent review won => 409
  UPDATE bill SET status='paid', paid_at = reviewed_at
  first-payment activation, same as the record path
COMMIT
```

## Owner rejects

`paymentService.Reject`: reason required, status guarded, no bill change. The
`WHERE status='pending_review'` predicate makes a lost race a 409 rather than a
silent second rejection.

A rejected row falls outside `uq_payment_per_bill_active`, so the slot is free again
and the tenant can submit a corrected proof.

## Concurrency

Every mutation is guarded by a lock *and* a database constraint, so correctness does
not depend on check-then-act:

| Guard | Protects against |
| --- | --- |
| `uq_payment_per_bill_active` (partial unique on `bill_id`) | two active payments for one bill, including simultaneous submissions that both passed the status check |
| `bills ... FOR UPDATE` | concurrent payment attempts racing the paid transition |
| `payments ... FOR UPDATE` + `WHERE status='pending_review'` | double verify, double reject, verify-vs-reject races |
| `payment_proofs ... FOR UPDATE SKIP LOCKED` | two scan workers claiming the same proof |
| `uq_payment_proof_per_payment` | two proofs on one payment |

Lock order in every write path is bill → payment (or payment → bill in the review
path, where the payment is the entry point). Both orders exist, but the review path
only ever touches one bill via one payment, so there is no cycle.

## Gaps closed by the merge

The two problems recorded here before the merge are gone:

- **Orphan pending submissions.** An owner settling a bill directly used to leave a
  tenant's `pending_review` submission stranded, and approving it later failed with
  "bill already paid". Now the owner path returns 409 `ErrPaymentUnderReview` and
  the owner must resolve the claim.
- **Notes dropped on approve.** Approval used to build a fresh payment row and
  carried over neither the tenant's notes nor the review notes, so
  approval-created payments always had `notes = NULL`. There is only one row now, so
  there is nothing to drop.

## Gaps still open

- **`ai_destination_matches` is always NULL.** No owner payout account exists in the
  schema, so a correct-amount, correct-date transfer into the *wrong account* still
  scores `ok`. Needs an owner-bank-account table first.
- **`PROOF_SCANNER=noop`** is the only implementation; every proof currently lands
  `failed` / `not_ok` for manual review.
- **No repository-level (real DB) test suite.** `uq_payment_per_bill_active` is now
  the only thing preventing a double payment, and it has no automated coverage —
  the service tests stub the repository and cannot model a partial index.
- **No rate limiting** on repeated uploads or submissions, and **no audit log**
  beyond `reviewed_by` / `reviewed_at`.
- **Gateway webhook is unimplemented.** When built it must set `status='verified'`
  explicitly; only a signature-verified webhook may mark a bill paid (BR-023).
- **Orphaned objects.** A replaced proof leaves the old file in the bucket. The
  production credential has no `s3:DeleteObject` (see [File Upload](file-upload.md)),
  so cleanup needs a lifecycle policy rather than an application delete.
