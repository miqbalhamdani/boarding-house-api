# API Specification

## API Style
REST JSON API.

Base path:

```text
/api/v1
```

## Authentication
Owner endpoints require owner access token.
Tenant portal endpoints require tenant access token.
Payment webhook endpoint uses gateway signature verification, not user JWT.

Example header:

```http
Authorization: Bearer <token>
```

## Common Response Format

### Success
```json
{
  "data": {},
  "message": "Success"
}
```

### Error
```json
{
  "error": {
    "code": "VALIDATION_ERROR",
    "message": "Payment amount must equal bill amount",
    "fields": {}
  }
}
```

## Auth API

### Register Owner
`POST /auth/owner/register`

Request:
```json
{
  "business_name": "Kos Budi",
  "full_name": "Owner Name",
  "email": "owner@example.com",
  "password": "password123",
  "phone_number": "08123456789"
}
```

### Login Owner
`POST /auth/owner/login`

### Login Tenant
`POST /auth/tenant/login`

### Owner Profile (Me)
`GET /owner/me`

Requires an owner access token. `owner_id` and `owner_user_id` are derived from
the token — never from query or body. Returns the profile only; no auth tokens.

Response:
```json
{
  "data": {
    "owner_id": "uuid",
    "owner_user_id": "uuid",
    "business_name": "Kos Budi",
    "full_name": "Owner Name",
    "email": "owner@example.com",
    "phone_number": "08123456789",
    "status": "active"
  },
  "message": "Success"
}
```

## Room API

### List Rooms
`GET /owner/rooms?status=available&search=101&page=1&limit=20`

### Create Room
`POST /owner/rooms`

Request:
```json
{
  "room_number": "101",
  "room_name": "Room 101",
  "monthly_rent": 2000000,
  "status": "available",
  "notes": "Near front door"
}
```

### Get Room Detail
`GET /owner/rooms/{room_id}?status=unpaid&page=1&limit=20`

Returns the room plus its current tenant (null when vacant) and paginated bill history for the room. Query params (`status`, `page`, `limit`) filter/paginate `bill_history` only.

Response:
```json
{
  "data": {
    "room": {
      "id": "...",
      "room_number": "101",
      "room_name": "Room 101",
      "monthly_rent": 2000000,
      "status": "occupied",
      "notes": null,
      "created_at": "...",
      "updated_at": "..."
    },
    "current_tenant": {
      "tenant_id": "...",
      "full_name": "Budi Santoso",
      "phone_number": "0812...",
      "email": "budi@example.com",
      "room_assignment_id": "...",
      "assignment_status": "active",
      "start_date": "...",
      "end_date": null,
      "monthly_rent": 2000000,
      "payment_due_day": 5
    },
    "bill_history": {
      "bills": [ { "id": "...", "billing_month": "2026-07", "amount": 2000000, "status": "unpaid", "...": "..." } ],
      "total": 12,
      "page": 1,
      "limit": 20
    }
  },
  "message": "Success"
}
```

### Update Room
`PATCH /owner/rooms/{room_id}`

### Delete Room
`DELETE /owner/rooms/{room_id}`

## Tenant API

### List Tenants
`GET /owner/tenants?status=active&search=budi&page=1&limit=20`

### Create Tenant
`POST /owner/tenants`

Request:
```json
{
  "full_name": "Budi Santoso",
  "phone_number": "081234567890",
  "email": "budi@example.com",
  "identity_number": "317300001",
  "emergency_contact_name": "Siti",
  "emergency_contact_phone": "081299988877"
}
```

### Get Tenant Detail
`GET /owner/tenants/{tenant_id}?status=unpaid&page=1&limit=20`

Returns the tenant plus their current room (null when unassigned) and paginated bill history for the tenant. Query params (`status`, `page`, `limit`) filter/paginate `bill_history` only.

Response:
```json
{
  "data": {
    "tenant": {
      "id": "...",
      "full_name": "Budi Santoso",
      "phone_number": "0812...",
      "email": "budi@example.com",
      "identity_number": "317300001",
      "emergency_contact_name": "Siti",
      "emergency_contact_phone": "081299988877",
      "status": "active",
      "has_portal_access": true,
      "created_at": "...",
      "updated_at": "..."
    },
    "current_room": {
      "room_id": "...",
      "room_number": "101",
      "room_name": "Room 101",
      "room_assignment_id": "...",
      "assignment_status": "active",
      "start_date": "...",
      "end_date": null,
      "monthly_rent": 2000000,
      "payment_due_day": 5
    },
    "bill_history": {
      "bills": [ { "id": "...", "billing_month": "2026-07", "amount": 2000000, "status": "unpaid", "...": "..." } ],
      "total": 12,
      "page": 1,
      "limit": 20
    }
  },
  "message": "Success"
}
```

### Update Tenant
`PATCH /owner/tenants/{tenant_id}`

## Tenant Onboarding API

### Assign Tenant to Room
`POST /owner/onboarding/assign-room`

Request:
```json
{
  "tenant_id": "uuid",
  "room_id": "uuid",
  "start_date": "2026-07-10",
  "monthly_rent": 2000000,
  "payment_due_day": 10
}
```

Response:
```json
{
  "data": {
    "room_assignment_id": "uuid",
    "first_bill_id": "uuid",
    "tenant_status": "pending_payment",
    "room_status": "reserved"
  }
}
```

### Cancel Onboarding
`POST /owner/onboarding/{room_assignment_id}/cancel`

## Billing API

### List Bills
`GET /owner/bills?status=unpaid&billing_month=2026-07&page=1&limit=20`

Each bill row is denormalized with `tenant_name`, `room_number` and `room_name`
so the list can be rendered without extra lookups. Results are ordered by
`due_date` descending (most recent due date first), then `created_at` descending.

### Get Bill Detail
`GET /owner/bills/{bill_id}`

Returns the bill with the same denormalized `tenant_name`, `room_number` and
`room_name` fields alongside the core bill fields.

### Generate Monthly Bills Manually
`POST /owner/bills/generate-monthly`

Request:
```json
{
  "billing_month": "2026-07"
}
```

This is a backup endpoint. A scheduled job should generate bills automatically.

### Mark Overdue Bills
`POST /owner/bills/mark-overdue`

Optional admin/system endpoint to update overdue bill statuses.

## Payment API

Owner-recorded payments and tenant-submitted payment proofs are one concept with
one table. A payment row is created the moment a payment is claimed; its `status`
(`pending_review` | `verified` | `rejected`) decides whether it counts.

Only `verified` means money received. A bill becomes paid, and a first payment
activates a tenancy, at exactly one moment: when a payment reaches `verified`.

| Caller | Endpoint | Resulting status | Marks bill paid? |
| --- | --- | --- | --- |
| Owner | `POST /owner/bills/{bill_id}/payments` | `verified` | yes, immediately |
| Tenant | `POST /tenant/bills/{bill_id}/payment-proofs` | `pending_review` | no |
| Owner | `POST /owner/payments/{payment_id}/verify` | `verified` | yes |
| Owner | `POST /owner/payments/{payment_id}/reject` | `rejected` | no |

At most one *active* (`pending_review` or `verified`) payment may exist per bill
(BR-030). A `rejected` payment does not occupy that slot, so a tenant whose claim
was declined can submit a corrected proof for the same bill.

### Record a Payment
`POST /owner/bills/{bill_id}/payments`

The owner is the authority on their own books, so this payment is `verified` on
creation. `proof_object_key` is optional: cash has no receipt, while a transfer
receipt that arrived out of band can be attached for the record. Attaching one
does not downgrade the payment to review — it is stored and queued for the AI
scan, whose verdict lands afterwards.

Request:
```json
{
  "amount": 2000000,
  "payment_method": "bank_transfer",
  "payment_date": "2026-07-10T10:00:00Z",
  "reference_number": "TRX-001",
  "notes": "Receipt sent over WhatsApp",
  "proof_object_key": "payment-proofs/owners/{owner_id}/{uuid}.jpg"
}
```

Rules:
- `bill_id` comes from the path; `owner_id` from the owner token. Neither is ever
  accepted from the body.
- amount must equal the bill amount exactly (BR-019); partial and over payments
  are rejected with 400
- `payment_date` is optional and defaults to the server's current time
- when present, `proof_object_key` must sit directly under
  `payment-proofs/owners/{owner_id}/` — a tenant-scoped key is rejected (400), so
  an owner cannot staple another tenant's upload onto this bill
- 404 NOT_FOUND: bill does not exist or belongs to another owner (BR-001)
- 409 CONFLICT: bill already paid or cancelled, an active payment already exists,
  or **a tenant proof for this bill is awaiting review** — that claim must be
  verified or rejected rather than recorded over, so the tenant's proof is never
  silently discarded

Response `201` with the created payment; the recording owner-user is stamped as
`reviewed_by`.

### Submit Payment Proof (tenant)
`POST /tenant/bills/{bill_id}/payment-proofs`

A screenshot is a payment *claim*, never a confirmation. This creates a
`pending_review` payment and changes nothing else: the bill stays unpaid/overdue,
no tenancy activates, and nothing counts as collected.

The proof image is uploaded first via `POST /tenant/uploads/presign` (category
`payment-proof`) plus a direct upload to the object store; the body carries only
the resulting key.

Request:
```json
{
  "proof_object_key": "payment-proofs/owners/{owner_id}/tenants/{tenant_id}/{uuid}.jpg",
  "payment_method": "bank_transfer",
  "notes": "Transferred from BCA this morning"
}
```

The tenant declares almost nothing. Amount and transfer date are read off the
receipt by the async AI scan rather than typed in, so the verdict compares a
machine reading against the authoritative bill amount instead of comparing two
numbers the tenant supplied. The payment's amount is the bill amount — under
BR-019 that is the only legal value.

Rules:
- `proof_object_key` must sit under the caller's own token-derived
  `payment-proofs/owners/{owner_id}/tenants/{tenant_id}/` prefix and the object
  must exist — another tenant's key, a traversal, an extra path segment, or a
  disallowed extension are all rejected (400). The key prefix *is* the isolation
  guarantee.
- `payment_method` is an optional hint, defaulting to `other`; the scan may read
  the real method off the receipt onto the proof
- **re-submitting replaces the proof on the existing pending claim** and resets its
  AI verdict, rather than creating a second claim. That is how a tenant corrects a
  wrong upload — there is no cancel endpoint.
- 404 NOT_FOUND: bill does not exist or belongs to another tenant (BR-002)
- 409 CONFLICT: bill already paid or cancelled

Response `201`:
```json
{
  "data": {
    "id": "uuid",
    "bill_id": "uuid",
    "status": "pending_review",
    "amount": 2000000,
    "proof": { "id": "uuid", "ai_status": "pending" },
    "created_at": "2026-07-15T07:20:00Z"
  },
  "message": "Payment proof submitted for review"
}
```

### Verify a Payment
`POST /owner/payments/{payment_id}/verify`

Accepts a pending claim. In one DB transaction the payment becomes `verified`, the
bill becomes `paid`, and a first payment activates the tenant, assignment, and
room (BR-006, BR-008, BR-029).

When the AI read a transfer date off the receipt, that becomes the payment's
`payment_date`: the money moved when the receipt says it did, not when the owner
clicked verify.

Request: `{ "review_notes": "Matches my bank statement" }` (optional)

- 400 VALIDATION_ERROR: the bill amount changed since the claim, so it no longer
  matches
- 404 NOT_FOUND: payment does not exist or belongs to another owner
- 409 CONFLICT: payment is not pending (already reviewed, or a concurrent review
  won the race), or the bill is already paid or cancelled

### Reject a Payment
`POST /owner/payments/{payment_id}/reject`

Declines a pending claim. No payment completes and the bill is untouched. The
rejected row is kept as an audit trail and frees the active-payment slot so the
tenant can retry.

Request:
```json
{
  "reason": "incorrect_amount",
  "review_notes": "The receipt shows a different figure than the bill"
}
```

`reason` is required (max 80). Suggested values: `payment_not_found`,
`incorrect_amount`, `incorrect_destination`, `unclear_proof`, `duplicate_proof`,
`wrong_billing_month`, `other`.

- 400 VALIDATION_ERROR: reason missing or too long
- 404 / 409 as for verify

Reviewer identity always comes from the owner-user token, never the body.

### List Payments
`GET /owner/payments?status=verified&tenant_id=uuid&month=2026-07&page=1&limit=20`

`status` **defaults to `verified`** when omitted. This endpoint is the revenue
list, so an unreviewed tenant claim never appears unless asked for by name. The
owner's review queue is the same endpoint with `?status=pending_review`; its count
also surfaces on the dashboard as `pending_payment_reviews`.

Rows carry the denormalized `tenant_name`, `room_number`, `billing_month`, and
`bill_amount`. Ordered by `payment_date` descending.

### Get Payment Detail
`GET /owner/payments/{payment_id}`

Returns a payment in **any** status — reading one pending claim is what the review
screen does, so there is deliberately no status filter here.

When a proof is attached it is embedded under `proof`, including a short-lived
presigned `proof_view_url` (`STORAGE_PROOF_PRESIGN_TTL_MINUTES`, default 15). The
object key is never serialized and presigned URLs are never logged.

The proof carries the AI verdict — `ai_recommendation` (`ok` | `not_ok`) plus the
three checks behind it, so the owner can see *why* a proof looks wrong:

| Field | Meaning |
| --- | --- |
| `ai_amount_matches` | the receipt amount equals the bill amount (BR-019) |
| `ai_date_valid` | the transfer date is neither in the future nor from before this billing period |
| `ai_destination_matches` | **always null today** — no owner payout account exists to compare against |

A null check means "could not be evaluated", which is different from `false`
("evaluated and failed"); an unevaluated check alone never turns the
recommendation to `not_ok`.

```json
{
  "data": {
    "id": "uuid",
    "status": "pending_review",
    "amount": 2000000,
    "payment_source": "manual",
    "tenant_name": "Budi Santoso",
    "room_number": "A-01",
    "billing_month": "2026-07",
    "bill_amount": 2000000,
    "proof": {
      "id": "uuid",
      "submitter_notes": "Paid via BCA transfer",
      "extracted_amount": 2000000,
      "extracted_transfer_date": "2026-07-15T07:17:00Z",
      "extracted_sender_name": "Budi Santoso",
      "extracted_sender_bank": "BCA",
      "extracted_reference_number": "TRX-00192",
      "ai_recommendation": "ok",
      "ai_amount_matches": true,
      "ai_date_valid": true,
      "ai_status": "done",
      "ai_scanned_at": "2026-07-15T07:20:31Z",
      "ai_attempts": 1,
      "proof_view_url": "https://s3.example.com/...?X-Amz-Signature=..."
    }
  },
  "message": "Success"
}
```

### Get My Payment for a Bill (tenant)
`GET /tenant/bills/{bill_id}/payment`

The latest payment for one of the tenant's own bills, in any status. Drives the
portal's per-bill state: "under review", "rejected — here is why" (via
`review_reason` / `review_notes`), or "paid". Returns 404 when the bill has no
payment, does not exist, or belongs to another tenant — deliberately
indistinguishable.

## Payment Gateway API

### Create Checkout Link for Bill
`POST /owner/bills/{bill_id}/gateway-checkout`

Owner can create or refresh a payment link for a tenant.

Request:
```json
{
  "provider": "midtrans"
}
```

Response:
```json
{
  "data": {
    "gateway_transaction_id": "uuid",
    "provider": "midtrans",
    "checkout_url": "https://gateway.example/checkout/abc",
    "status": "pending",
    "expires_at": "2026-07-10T23:59:59Z"
  }
}
```

### Tenant Create Checkout Link
`POST /tenant/bills/{bill_id}/pay`

Tenant creates checkout for their own unpaid bill.

Request:
```json
{
  "provider": "midtrans"
}
```

Response:
```json
{
  "data": {
    "checkout_url": "https://gateway.example/checkout/abc",
    "status": "pending"
  }
}
```

### Get Gateway Transaction Status
`GET /owner/gateway-transactions/{gateway_transaction_id}`

### Payment Gateway Webhook
`POST /webhooks/payment-gateway/{provider}`

This endpoint receives payment notifications from gateway providers.

Important implementation requirements:
- verify provider signature
- store raw payload
- process idempotently
- update gateway transaction status
- create payment record only once
- mark bill as paid only for successful payment status

Generic response:
```json
{
  "message": "Webhook received"
}
```

## Dashboard API

### Owner Dashboard Summary
`GET /owner/dashboard/summary?month=2026-07`

Response:
```json
{
  "data": {
    "total_rooms": 10,
    "available_rooms": 3,
    "occupied_rooms": 7,
    "active_tenants": 7,
    "unpaid_bills": 2,
    "overdue_bills": 1,
    "gateway_pending_bills": 1,
    "paid_bills_this_month": 5,
    "collected_amount_this_month": 10000000,
    "pending_payment_reviews": 2,
    "unpaid_bills_list": {
      "bills": [ { "id": "...", "billing_month": "2026-07", "amount": 2000000, "status": "unpaid" } ],
      "total": 2,
      "page": 1,
      "limit": 5
    },
    "overdue_bills_list": {
      "bills": [ { "id": "...", "billing_month": "2026-06", "amount": 2000000, "status": "overdue" } ],
      "total": 1,
      "page": 1,
      "limit": 5
    },
    "gateway_pending_bills_list": {
      "bills": [ { "id": "...", "billing_month": "2026-07", "amount": 2000000, "status": "gateway_pending" } ],
      "total": 1,
      "page": 1,
      "limit": 5
    },
    "recent_payments": {
      "payments": [ { "id": "...", "amount": 2000000, "payment_date": "2026-07-05T00:00:00Z", "payment_method": "cash" } ],
      "total": 5,
      "page": 1,
      "limit": 5
    }
  }
}
```

The nine top-level counts are unchanged. The four list fields are short previews
(capped at 5 rows each; the `total` reports the full owner-scoped count). The bill
lists reflect current outstanding state; `recent_payments` is scoped to `month`.

## Tenant Portal API

### My Profile
`GET /tenant/me`

### My Room Assignment
`GET /tenant/my-room`

### My Bills
`GET /tenant/bills?status=unpaid&page=1&limit=20`

### My Bill Detail
`GET /tenant/bills/{bill_id}`

### My Payments
`GET /tenant/payments?status=verified&page=1&limit=20`

`status` defaults to `verified`: a proof still awaiting the owner's review must not
read as "paid" in the tenant's history. Pass `?status=pending_review` to list
outstanding claims.

### Submit Payment Proof
`POST /tenant/bills/{bill_id}/payment-proofs` — see the Payment API section.

### My Payment for a Bill
`GET /tenant/bills/{bill_id}/payment` — see the Payment API section.

## Uploads API

Direct-to-storage image uploads. The backend never proxies file bytes: it
issues a short-lived presigned POST policy, and the frontend uploads the file
straight to the object store (MinIO/S3).

### Create Presigned Upload URL
`POST /owner/uploads/presign` (owner token)
`POST /tenant/uploads/presign` (tenant token)

Request:
```json
{
  "category": "payment-proof",
  "content_type": "image/jpeg"
}
```

Categories (allow-list): `payment-proof` (both — tenants submit their own proof,
owners submit one on a tenant's behalf), `room-photo` (owner only), `image`
(both). Content types (allow-list): `image/jpeg`, `image/png`, `image/webp`.

Every category maps to its own top-level folder in the shared bucket, and the
server generates the whole key — the client never chooses it. A tenant token
yields a key with a tenant segment; an owner token yields one without:

| Category | Caller | Object key |
| --- | --- | --- |
| `payment-proof` | tenant | `payment-proofs/owners/{owner_id}/tenants/{tenant_id}/{uuid}.{ext}` |
| `payment-proof` | owner | `payment-proofs/owners/{owner_id}/{uuid}.{ext}` |
| `room-photo` | owner | `room-photos/owners/{owner_id}/{uuid}.{ext}` |
| `image` | either | `images/owners/{owner_id}/{uuid}.{ext}` |

Response:
```json
{
  "data": {
    "object_key": "payment-proofs/owners/{owner_id}/tenants/{tenant_id}/{uuid}.jpg",
    "upload_url": "https://s3.storage.jadigampang.com/second-house",
    "fields": {
      "bucket": "second-house",
      "key": "payment-proofs/owners/.../{uuid}.jpg",
      "Content-Type": "image/jpeg",
      "policy": "eyJ...",
      "x-amz-algorithm": "AWS4-HMAC-SHA256",
      "x-amz-credential": "...",
      "x-amz-date": "...",
      "x-amz-signature": "..."
    },
    "expires_at": "2026-07-18T10:15:00Z",
    "max_size_bytes": 5242880
  },
  "message": "Upload URL created"
}
```

The frontend then sends `POST {upload_url}` as `multipart/form-data` with every
entry from `fields` first and the file as the final `file` field. The object
store enforces the exact key, exact content type and 1..5MB size range from
the signed policy and answers `204 No Content` on success.

Rules:
- object keys are server-generated (token-derived owner/tenant prefix + UUID);
  the client never chooses a key
- the URL expires after `STORAGE_UPLOAD_PRESIGN_TTL_MINUTES` (default 15)
- 400 VALIDATION_ERROR: unknown category, category not allowed for the caller's
  role, or unsupported content type

## Retired Endpoints

The following endpoints were removed when the manual-payment and payment-proof
features were merged into the single payment lifecycle above. They are listed here
so a stale client gets a name to search for, not because any alias exists — two
write paths for one concept is exactly what the merge removed.

```text
POST /owner/payments/manual                                  -> POST /owner/bills/{bill_id}/payments
POST /owner/bills/{bill_id}/manual-payment-submissions        -> POST /owner/bills/{bill_id}/payments (with proof_object_key)
POST /tenant/bills/{bill_id}/manual-payment-submissions       -> POST /tenant/bills/{bill_id}/payment-proofs
GET  /tenant/bills/{bill_id}/manual-payment-submission        -> GET  /tenant/bills/{bill_id}/payment
POST /tenant/manual-payment-submissions/{id}/cancel           -> removed; re-submit the proof instead
GET  /owner/manual-payment-submissions                        -> GET  /owner/payments?status=pending_review
GET  /owner/manual-payment-submissions/{id}                   -> GET  /owner/payments/{payment_id}
POST /owner/manual-payment-submissions/{id}/approve           -> POST /owner/payments/{payment_id}/verify
POST /owner/manual-payment-submissions/{id}/reject            -> POST /owner/payments/{payment_id}/reject
```
