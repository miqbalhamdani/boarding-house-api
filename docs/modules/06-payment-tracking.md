# Module 06: Payment Tracking

## Goal
Record payments and update bills.

`payments` is the single source of truth for the whole payment lifecycle. A row is
created the moment a payment is claimed, and `status` decides whether it counts as
money received.

This module covers what an owner records directly. Module 10 (Payment Verification
& Proof) covers what a tenant submits and how the owner reviews it. They share one
table and one code path; read both.

## Scope
Included:
- owner payment recording, with an optional proof file attached
- gateway successful payment recording
- payment list (revenue) and review queue
- payment detail
- bill paid status transition
- first payment activation logic
- owner verify / reject of a tenant's pending claim (specified in Module 10)

Excluded:
- partial payments
- refunds
- payment allocation across multiple bills
- automatic verification of a tenant's proof

## Main Tables
- bills
- payments
- payment_proofs
- payment_gateway_transactions

## Payment Statuses

```text
pending_review   a claim awaiting owner review; changes nothing
verified         money received; the bill is paid
rejected         claim declined; the bill is untouched and a retry is allowed
```

An owner recording a payment is the authority on their own books, so it is created
`verified`. A tenant submitting proof is making a claim, so it is created
`pending_review`. Only `verified` marks a bill paid, activates a tenancy, or counts
as revenue.

## API Endpoints
- `POST /owner/bills/{bill_id}/payments` — record a payment (proof optional)
- `GET /owner/payments` — `?status=` defaults to `verified`
- `GET /owner/payments/{payment_id}`
- `POST /owner/payments/{payment_id}/verify`
- `POST /owner/payments/{payment_id}/reject`

## Business Rules
- Payment amount must equal bill amount.
- Bill must not already be paid or cancelled.
- A bill can have at most one verified payment, and at most one active (verified or
  pending-review) payment. A rejected payment does not block a retry (BR-030).
- Manual payment source is `manual`. Gateway payment source is `gateway`.
- Payment creation and bill update must be in one database transaction.
- An attached proof must be written in the same transaction as its payment.
- If the paid bill is the first bill for a pending assignment, activate the tenant,
  assignment, and room.
- Only `status = 'verified'` counts as money received. Every query that totals,
  counts, or lists payments as revenue must filter on it, and a list endpoint given
  no status must default to `verified`.
- Recording a payment on a bill that already has a pending tenant claim is rejected
  with 409: the claim must be verified or rejected, never silently overwritten.

## Acceptance Criteria
- Owner can record a payment, with or without a proof file.
- An owner-recorded payment is verified immediately and marks the bill paid.
- Partial and over amounts are rejected.
- Duplicate payment is rejected.
- Gateway success creates a payment once, with `status = 'verified'` set explicitly.
- Bill becomes paid after a verified payment, and only then.
- Pending and rejected payments never appear in the default payment list or in any
  dashboard revenue figure.
