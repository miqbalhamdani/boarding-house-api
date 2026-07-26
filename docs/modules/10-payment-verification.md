# Module 10: Payment Verification & Proof

## Goal

Let a tenant prove they paid a bill outside the application, and let the owner
review that proof, without ever letting a screenshot behave like a confirmed
payment.

This module and Module 06 (Payment Tracking) are two halves of one flow and share
one table. Module 06 covers what an owner records directly; this covers what a
tenant submits and how the owner reviews it. Read both.

## The Core Principle

**A screenshot is a payment claim, never a payment confirmation.**

Uploading proof does not create money. It creates a claim that a human then
accepts or declines. A bill becomes paid, and a tenancy activates, at exactly one
moment: when a payment reaches `verified`.

## Why One Table

Before this module was merged, a tenant's proof lived in
`manual_payment_submissions` and an owner's payment lived in `payments`. Two tables
tracked one concept, which produced three problems:

1. **Two write paths, two sets of rules.** The amount check, the bill-state gate,
   and the activation logic existed twice and could drift.
2. **Orphan claims.** An owner settling a bill through the payments table left a
   tenant's `pending_review` submission stranded forever; approving it later failed
   with "bill already paid".
3. **A two-step proof write.** A submission row was inserted, then its proof key
   linked in a second transaction. A crash between them left a claim with no proof
   that permanently blocked retries via the pending-submission unique index.

Now there is one row per payment attempt. `status` carries the lifecycle,
`payment_proofs` carries the file. All three problems disappear structurally: one
code path, one active payment per bill enforced by the database, and payment plus
proof written in a single transaction.

## Scope

In scope:
- tenant submits proof of an out-of-band payment (file uploaded directly to the
  object store, never through the API)
- re-submitting a corrected proof
- asynchronous AI extraction of the receipt's fields and a recommendation
- owner review queue, detail view with a short-lived presigned proof URL
- owner verify (which completes the payment) and reject (with a reason)

Out of scope:
- partial payments (BR-019)
- refunds, adjustments, multi-bill allocation
- automatic verification: the AI recommends, a human decides
- proof for gateway payments (the webhook is the proof there)

## Main Tables

```text
payments         -- the payment lifecycle; see docs/database-schema.md
payment_proofs   -- the receipt file + AI extraction, one per payment
bills            -- read and updated on verification
```

Full DDL lives in `docs/database-schema.md`. The essentials:

- `payments.status` is `pending_review` | `verified` | `rejected`
- `uq_payment_per_bill_active` is a partial unique index over
  `payments(bill_id) WHERE status IN ('pending_review','verified')` — at most one
  active payment per bill (BR-030), while a rejected one leaves the slot free
- `payment_proofs.payment_id` is the proof's only foreign key; owner, tenant, and
  bill scoping come from joining `payments`
- `payment_proofs.proof_object_key` holds an object *key*, not a URL

There is no `cancelled` status and no cancel endpoint. A tenant who uploaded the
wrong receipt submits again, which replaces the proof on their existing pending
claim and resets its AI verdict.

## Bill Status Behavior

A pending claim leaves the bill exactly as it was — `unpaid` or `overdue`. There is
no new bill status for "proof submitted"; the bill's own status never encodes
someone else's claim about it. The portal shows a claim's state by reading the
payment attached to the bill.

| Event | Payment status | Bill status |
| --- | --- | --- |
| Tenant submits proof | `pending_review` | unchanged (`unpaid` / `overdue`) |
| Tenant re-submits | `pending_review` (same row) | unchanged |
| Owner verifies | `verified` | `paid`, `paid_at` stamped |
| Owner rejects | `rejected` | unchanged |
| Owner records directly | `verified` | `paid`, `paid_at` stamped |

## API Endpoints

Request and response shapes are specified in `docs/api-spec.md` under
"Payment API". Summary:

| Method | Path | Actor |
| --- | --- | --- |
| POST | `/tenant/bills/{bill_id}/payment-proofs` | tenant submits or replaces a proof |
| GET | `/tenant/bills/{bill_id}/payment` | tenant sees their claim's state |
| GET | `/tenant/payments` | tenant history; `?status=` defaults to `verified` |
| POST | `/owner/bills/{bill_id}/payments` | owner records a payment (proof optional) |
| GET | `/owner/payments` | revenue list; `?status=` defaults to `verified` |
| GET | `/owner/payments?status=pending_review` | the review queue |
| GET | `/owner/payments/{payment_id}` | detail, any status, with proof + presigned URL |
| POST | `/owner/payments/{payment_id}/verify` | accept the claim |
| POST | `/owner/payments/{payment_id}/reject` | decline with a reason |

## Tenant Submission Flow

The API never receives file bytes. Three steps:

```text
1. POST /tenant/uploads/presign  { category: "payment-proof", content_type: "image/jpeg" }
   -> { object_key, upload_url, fields, expires_at, max_size_bytes }

2. POST {upload_url}  multipart/form-data: every entry from `fields`, then `file`
   -> 204 from the object store, which enforces the exact key, exact content type,
      and 1..5MB size range pinned in the signed policy

3. POST /tenant/bills/{bill_id}/payment-proofs  { proof_object_key: object_key }
```

Server-side validation on step 3, in order:

```text
validate payment_method (if given) against the allow-list
validate proof_object_key sits under payment-proofs/owners/{token owner}/tenants/{token tenant}/
  and has exactly one path segment with a jpg/png/webp extension
stat the object: must exist, be non-empty, be <= 5MB, be an allowed image type
BEGIN
  lock the bill (owner-scoped) FOR UPDATE
  reject unless bill.tenant_id == token tenant     -> 404
  reject if bill is paid or cancelled              -> 409
  lock any active payment for the bill FOR UPDATE
    if verified        -> 409 already paid
    if pending_review  -> replace the proof, refresh the payment, COMMIT, return
    if none            -> insert pending_review payment + insert proof
COMMIT
```

Two things worth noting about that order. Cheap validation runs before any lock is
taken. And the payment and its proof are inserted inside the same transaction,
which is what allows `proof_object_key` to be `NOT NULL` — the old two-step
insert-then-link sequence is gone.

### What the tenant does *not* declare

The tenant sends a proof key, an optional payment-method hint, and optional notes.
They do not send the amount or the transfer date.

That is deliberate. The payment's amount is the bill amount, because under BR-019
that is the only legal value. The receipt's amount and date are read by the AI scan
into `payment_proofs.extracted_*`, and the verdict compares that machine reading
against the authoritative bill. Asking the tenant to type the amount and then
"checking" the AI reading against it would compare two untrusted numbers and prove
nothing.

## Asynchronous AI Scan

A submitted proof is queued (`ai_status = 'pending'`) and the request returns
immediately. A background worker scans it and writes back the extracted fields plus
a recommendation. Verification remains a human action — the worker has no way to
change `payments.status` at all; its repository interface does not expose it.

Design split, `internal/proofscan` vs `internal/service`:

- **`proofscan.Scanner` only extracts.** It reads the receipt and returns facts, or
  `ErrIncomplete` when it cannot read the amount and transfer date. It makes no
  judgement.
- **`service.DeriveProofVerdict` only judges.** Given extracted facts plus the
  payment's bill, it computes the three booleans and the recommendation
  deterministically. No model call, fully unit tested.

This keeps the decision rule stable regardless of which scanner produced the facts,
and makes swapping the scanner a config change.

### The verdict

`ai_recommendation` is `ok` or `not_ok`. The three checks behind it:

| Field | Check |
| --- | --- |
| `ai_amount_matches` | receipt amount == bill amount (BR-019, exact — over *and* under fail) |
| `ai_date_valid` | transfer date not in the future, and not more than 7 days before the billing period start |
| `ai_destination_matches` | **always NULL today** |

`NULL` means "could not be evaluated" and is deliberately distinct from `false`
("evaluated and failed"). An unevaluated check alone never turns the recommendation
to `not_ok`; the reason is spelled out in `ai_notes` for the owner to weigh.

The 7-day grace on the date exists because tenants routinely pay early and some
receipts show an initiation rather than a settlement date. A receipt from well
before the period is very likely a re-used screenshot for an earlier bill.

**Known gap — destination is never checked.** There is no owner payout account
anywhere in the schema to compare a receipt's destination against, so
`ai_destination_matches` stays `NULL` and the notes say so. This means a
correct-amount, correct-date transfer into the *wrong account* still scores `ok`.
Closing it requires an owner-bank-account table first; until then this check is the
owner's job, and pretending otherwise would be worse than the gap.

### Worker mechanics

```text
every PROOF_SCAN_INTERVAL_SECONDS (default 30):
  claim up to PROOF_SCAN_BATCH rows (default 5):
    SELECT ... WHERE ai_status='pending' AND ai_attempts < PROOF_SCAN_MAX_ATTEMPTS
    ORDER BY created_at LIMIT n FOR UPDATE SKIP LOCKED
    then UPDATE ai_attempts = ai_attempts + 1        -- committed BEFORE scanning
  for each claim:
    load the scan target (bill amount, billing period) -- authoritative figures
    scan, outside any transaction, with a 60s timeout  -- never hold a lock over network I/O
    write back: extracted fields + booleans + recommendation, ai_status done|failed
```

- `FOR UPDATE SKIP LOCKED` makes multiple API replicas safe with no leader election.
- Incrementing `ai_attempts` before the scan means a crash mid-scan burns one
  attempt instead of re-claiming the same row forever; `ai_attempts` is also the
  poison-pill backstop.
- A scan failure is recorded on the row, not returned — one unreadable receipt must
  not stop the batch.

**It fails closed.** A scan that errors, times out, or cannot read the mandatory
fields lands `ai_status = 'failed'` with `ai_recommendation = 'not_ok'`, so a human
still reviews it. The default `PROOF_SCANNER=noop` extracts nothing, which means
every proof lands there. A scanner that defaulted to `ok` would train owners to
click through a verdict that means nothing.

Configuration (`.env`): `PROOF_SCANNER`, `PROOF_SCAN_INTERVAL_SECONDS`,
`PROOF_SCAN_BATCH`, `PROOF_SCAN_MAX_ATTEMPTS`.

Deferred on purpose: a real model implementation; exponential backoff and a
dead-letter table (the attempt cap suffices); a separate worker binary (the
extraction point is `NewProofScanWorker`, so promoting it later is a `main.go`
change); a manual re-scan endpoint; auto-verify on `ok`.

## Owner Review Flow

```text
GET /owner/payments?status=pending_review     -- the queue, also counted on the dashboard
GET /owner/payments/{payment_id}              -- proof + presigned view URL + AI verdict
  -> POST .../verify   or   POST .../reject
```

### Verification

```text
read the proof (for its extracted transfer date)
BEGIN
  lock the payment FOR UPDATE
    reject unless status == pending_review          -> 409
  lock the bill FOR UPDATE
    reject if paid or cancelled                     -> 409
    reject if payment.amount != bill.amount         -> 400  (the bill changed since the claim)
  UPDATE payment: status='verified', reviewed_by, reviewed_at, review_notes,
                  payment_date = extracted transfer date when the AI read one
                  ... WHERE status='pending_review'   -- no-op if a concurrent review won
  UPDATE bill: status='paid', paid_at
  if assignment.status == 'pending_payment':
      activate assignment -> activate tenant -> occupy room   (BR-006, BR-008)
COMMIT
```

Using the extracted transfer date as `payment_date` means the record says the money
moved when the receipt says it did, not when the owner got around to clicking
verify. This is also the only place the AI's output feeds the payment record itself.

Note what verification *is* now: a single-row `UPDATE`. Before the merge, approval
inserted a payments row and updated a submissions row inside one transaction. The
double write is gone, so the approve path can no longer half-commit.

### Rejection

Requires a reason. No payment completes, the bill is untouched, and the rejected
row falls outside `uq_payment_per_bill_active`, freeing the slot for a corrected
submission. The row is kept as the audit trail of what was claimed and why it was
declined; `review_reason` and `review_notes` are what the tenant reads.

Suggested reasons: `payment_not_found`, `incorrect_amount`, `incorrect_destination`,
`unclear_proof`, `duplicate_proof`, `wrong_billing_month`, `other`.

### Owner recording over a pending claim

`POST /owner/bills/{bill_id}/payments` returns **409** when a tenant claim is
awaiting review on that bill. The owner must verify or reject it instead.

This is the fix for the orphan-claim bug described above. Recording over the claim
would discard the tenant's proof and strand the row; forcing a decision means every
claim gets resolved.

## File Storage Rules

Store proof files in private MinIO or another S3-compatible object store.

Do not store image binary data directly in PostgreSQL.

One shared private bucket (`STORAGE_BUCKET`) holds every upload. Each upload
category owns a top-level folder inside it, so proofs never mix with room photos:

```text
{bucket}/
  payment-proofs/owners/{owner_id}/tenants/{tenant_id}/{uuid}.{extension}  # tenant-submitted
  payment-proofs/owners/{owner_id}/{uuid}.{extension}                      # owner-submitted
  room-photos/owners/{owner_id}/{uuid}.{extension}
  images/owners/{owner_id}/{uuid}.{extension}
```

Proof keys are server-generated by the presign endpoint (the uploader's filename
is never used) and the owner/tenant segments come from the auth token. On submit,
the key is re-validated against that exact prefix, so a tenant can only ever
reference a proof under their own folder.

Store the object key in the database, not a permanent public URL.

When an authorized user views the proof:

```text
frontend requests proof access
→ backend validates owner or tenant access
→ backend creates short-lived presigned URL
→ frontend displays the image
```

File validation rules:
- bucket must be private
- allowed MIME types: image/jpeg, image/png, image/webp
- maximum file size: 5 MB
- verify file content, not only filename extension
- generate server-side filename
- do not trust the original filename
- reject SVG and executable content
- remove image metadata when practical
- do not expose internal MinIO credentials to frontend

## Business Rules

### Submission rules
- A proof submission never marks a bill paid and never activates a tenancy.
- A proof may only be submitted for an unpaid, overdue, or gateway-pending bill.
- At most one active (pending or verified) payment per bill (BR-030).
- Re-submitting replaces the proof on the existing pending claim and re-queues the
  scan; it does not create a second claim.
- After a rejection, a new submission creates a fresh claim.
- The proof object must exist and pass the size/type checks before any DB write.

### Owner review rules
- Only the owner (or an owner-user) may verify or reject.
- Only a pending payment may be reviewed; a second review returns 409.
- Rejection requires a reason.
- `reviewed_by` / `reviewed_at` are always stamped, including on an owner's own
  directly recorded payment — the owner who keyed it in *is* the reviewer.

### Payment rules
- Only a verified payment marks a bill paid (BR-029) and counts as revenue.
- The amount must equal the bill amount exactly; partial and over payments are
  rejected (BR-019).
- Payment, bill update, and activation happen in one transaction.
- Payment and proof are written in one transaction.

### Multi-tenant rules
- `owner_id` comes from the owner token; `tenant_id` from the tenant token. Neither
  is ever accepted from a request body.
- A tenant may only reference a proof key under their own token-derived prefix.
- An owner may only reference a key directly under their own owner prefix — a
  tenant-scoped key is rejected, so an owner cannot staple another tenant's upload
  onto a bill.
- Cross-owner and cross-tenant access return 404, indistinguishable from
  not-existing.

## Security Requirements

- Never log presigned URLs or object keys alongside identifying data.
- Never serialize `proof_object_key` in an API response; issue a presigned URL.
- Presigned view URLs are short-lived (`STORAGE_PROOF_PRESIGN_TTL_MINUTES`).
- The signed POST policy pins the exact key, exact content type, and size range.
- Re-`Stat` the stored object on submit as defense in depth against out-of-band
  uploads.

Still open: rate limiting on repeated uploads and submissions, and an audit log for
verify/reject beyond the `reviewed_by` / `reviewed_at` columns.

## Acceptance Criteria

- A tenant can upload a proof and see their bill show "under review".
- A pending claim leaves the bill unpaid and the tenancy inactive.
- A pending claim is excluded from `GET /owner/payments` and from every dashboard
  revenue figure, and counted in `pending_payment_reviews`.
- Re-submitting replaces the proof and resets the AI verdict to pending.
- The owner sees the AI recommendation and the checks behind it before deciding.
- Verifying marks the bill paid, stamps the reviewer, and activates a first-payment
  tenancy.
- Rejecting leaves the bill untouched and lets the tenant submit a corrected proof.
- A second verify or reject on the same payment returns 409.
- An owner cannot record a payment over a pending tenant claim.
- Cross-owner and cross-tenant reads and writes return 404.
- A proof key from another tenant, another owner, a traversal, an extra path
  segment, or a disallowed extension is rejected with 400.
- A failed or unavailable scan leaves the proof for manual review, never approved.
