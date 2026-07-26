# Database Schema

## Notes
- Database examples use PostgreSQL-style types.
- Use UUID primary keys.
- Store money as integer values.
- Every owner-owned business table includes `owner_id`.
- Enforce owner isolation in every query.

## Tables Overview

```text
owners
owner_users
tenants
rooms
room_assignments
bills
payments
payment_proofs
payment_gateway_transactions
payment_gateway_webhook_events
```

## owners
Stores owner workspace/account.

```sql
CREATE TABLE owners (
  id UUID PRIMARY KEY,
  business_name VARCHAR(150),
  full_name VARCHAR(150) NOT NULL,
  email VARCHAR(150) NOT NULL UNIQUE,
  phone_number VARCHAR(30),
  created_at TIMESTAMP NOT NULL,
  updated_at TIMESTAMP NOT NULL,
  deleted_at TIMESTAMP
);
```

## owner_users
Stores login users for owner workspace. MVP can use one user per owner, but this keeps the schema ready for future staff/admin support.

```sql
CREATE TABLE owner_users (
  id UUID PRIMARY KEY,
  owner_id UUID NOT NULL REFERENCES owners(id),
  full_name VARCHAR(150) NOT NULL,
  email VARCHAR(150) NOT NULL UNIQUE,
  password_hash TEXT NOT NULL,
  status VARCHAR(30) NOT NULL DEFAULT 'active',
  created_at TIMESTAMP NOT NULL,
  updated_at TIMESTAMP NOT NULL,
  deleted_at TIMESTAMP
);
```

## tenants
Stores tenant profiles and tenant portal credentials.

```sql
CREATE TABLE tenants (
  id UUID PRIMARY KEY,
  owner_id UUID NOT NULL REFERENCES owners(id),
  full_name VARCHAR(150) NOT NULL,
  phone_number VARCHAR(30),
  email VARCHAR(150),
  password_hash TEXT,
  identity_number VARCHAR(100),
  emergency_contact_name VARCHAR(150),
  emergency_contact_phone VARCHAR(30),
  status VARCHAR(30) NOT NULL DEFAULT 'pending_payment',
  created_at TIMESTAMP NOT NULL,
  updated_at TIMESTAMP NOT NULL,
  deleted_at TIMESTAMP
);

CREATE INDEX idx_tenants_owner_id ON tenants(owner_id);
CREATE INDEX idx_tenants_status ON tenants(status);
```

Allowed status:

```text
pending_payment
active
moved_out
cancelled
```

## rooms
Stores room data.

```sql
CREATE TABLE rooms (
  id UUID PRIMARY KEY,
  owner_id UUID NOT NULL REFERENCES owners(id),
  room_number VARCHAR(50) NOT NULL,
  room_name VARCHAR(150),
  monthly_rent INTEGER NOT NULL,
  status VARCHAR(30) NOT NULL DEFAULT 'available',
  notes TEXT,
  created_at TIMESTAMP NOT NULL,
  updated_at TIMESTAMP NOT NULL,
  deleted_at TIMESTAMP,
  UNIQUE(owner_id, room_number)
);

CREATE INDEX idx_rooms_owner_id ON rooms(owner_id);
CREATE INDEX idx_rooms_status ON rooms(status);
```

Allowed status:

```text
available
reserved
occupied
maintenance
inactive
```

## room_assignments
Connects tenant to room.

```sql
CREATE TABLE room_assignments (
  id UUID PRIMARY KEY,
  owner_id UUID NOT NULL REFERENCES owners(id),
  tenant_id UUID NOT NULL REFERENCES tenants(id),
  room_id UUID NOT NULL REFERENCES rooms(id),
  start_date DATE NOT NULL,
  end_date DATE,
  monthly_rent INTEGER NOT NULL,
  payment_due_day INTEGER NOT NULL,
  status VARCHAR(30) NOT NULL DEFAULT 'pending_payment',
  created_at TIMESTAMP NOT NULL,
  updated_at TIMESTAMP NOT NULL,
  deleted_at TIMESTAMP
);

CREATE INDEX idx_room_assignments_owner_id ON room_assignments(owner_id);
CREATE INDEX idx_room_assignments_tenant_id ON room_assignments(tenant_id);
CREATE INDEX idx_room_assignments_room_id ON room_assignments(room_id);
CREATE INDEX idx_room_assignments_status ON room_assignments(status);
```

Allowed status:

```text
pending_payment
active
ended
cancelled
```

Recommended constraints:

```sql
-- Enforce in application or use partial indexes depending on DB support.
-- One active/pending assignment per room per owner.
-- One active/pending assignment per tenant per owner.
```

## bills
Stores monthly rent bills.

```sql
CREATE TABLE bills (
  id UUID PRIMARY KEY,
  owner_id UUID NOT NULL REFERENCES owners(id),
  tenant_id UUID NOT NULL REFERENCES tenants(id),
  room_id UUID NOT NULL REFERENCES rooms(id),
  room_assignment_id UUID NOT NULL REFERENCES room_assignments(id),
  bill_number VARCHAR(80) NOT NULL,
  bill_type VARCHAR(30) NOT NULL DEFAULT 'rent',
  billing_month CHAR(7) NOT NULL,
  billing_period_start DATE NOT NULL,
  billing_period_end DATE NOT NULL,
  amount INTEGER NOT NULL,
  due_date DATE NOT NULL,
  status VARCHAR(30) NOT NULL DEFAULT 'unpaid',
  paid_at TIMESTAMP,
  created_at TIMESTAMP NOT NULL,
  updated_at TIMESTAMP NOT NULL,
  deleted_at TIMESTAMP,
  UNIQUE(owner_id, bill_number),
  UNIQUE(room_assignment_id, billing_month)
);

CREATE INDEX idx_bills_owner_id ON bills(owner_id);
CREATE INDEX idx_bills_tenant_id ON bills(tenant_id);
CREATE INDEX idx_bills_status ON bills(status);
CREATE INDEX idx_bills_due_date ON bills(due_date);
```

Allowed status:

```text
unpaid
gateway_pending
paid
overdue
cancelled
```

## payments
Stores payments against bills, across their whole lifecycle. A payments row is
created the moment a payment is *claimed*; `status` decides whether it counts.

Only `status = 'verified'` means money received: it is the only status that marks
a bill paid, activates a tenancy, or contributes to revenue. Every read that
totals or lists money must filter on it.

```sql
CREATE TABLE payments (
  id UUID PRIMARY KEY,
  owner_id UUID NOT NULL REFERENCES owners(id),
  bill_id UUID NOT NULL REFERENCES bills(id),
  tenant_id UUID NOT NULL REFERENCES tenants(id),
  room_id UUID NOT NULL REFERENCES rooms(id),
  amount INTEGER NOT NULL,
  payment_date TIMESTAMP NOT NULL,
  payment_method VARCHAR(50) NOT NULL,
  payment_source VARCHAR(30) NOT NULL,
  gateway_transaction_id UUID REFERENCES payment_gateway_transactions(id),
  reference_number VARCHAR(150),
  notes TEXT,
  status VARCHAR(20) NOT NULL DEFAULT 'verified'
    CHECK (status IN ('pending_review', 'verified', 'rejected')),
  review_reason VARCHAR(80),
  review_notes TEXT,
  reviewed_by UUID REFERENCES owner_users(id),
  reviewed_at TIMESTAMP,
  created_at TIMESTAMP NOT NULL,
  updated_at TIMESTAMP NOT NULL
);

CREATE INDEX idx_payments_owner_id ON payments(owner_id);
CREATE INDEX idx_payments_tenant_id ON payments(tenant_id);
CREATE INDEX idx_payments_payment_date ON payments(payment_date);
CREATE INDEX idx_payments_status ON payments(status);

-- BR-030 restated: at most ONE *active* payment per bill. A rejected payment
-- deliberately falls outside the index so a tenant can submit a corrected proof
-- for the same bill.
CREATE UNIQUE INDEX uq_payment_per_bill_active
  ON payments (bill_id)
  WHERE status IN ('pending_review', 'verified');
```

Allowed `status`:

```text
pending_review   a claim awaiting owner review; changes nothing
verified         money received; the bill is paid
rejected         claim declined; the bill is untouched and a retry is allowed
```

There is no `cancelled` status. A tenant who uploaded the wrong receipt fixes it
by submitting again, which replaces the proof on their existing pending claim.

Who creates which status:

| Created by | Status | Effect |
| --- | --- | --- |
| Owner, `POST /owner/bills/{bill_id}/payments` | `verified` | bill paid + first-payment activation, immediately |
| Tenant, `POST /tenant/bills/{bill_id}/payment-proofs` | `pending_review` | nothing until the owner verifies |
| Gateway webhook (not yet implemented) | `verified` | must be set explicitly; only a signature-verified webhook may mark a bill paid (BR-023) |

Allowed `payment_source`:

```text
manual
gateway
```

Allowed `payment_method` examples:

```text
cash
bank_transfer
e_wallet
virtual_account
credit_card
qris
other
```

Suggested `review_reason` values (owner rejection):

```text
payment_not_found
incorrect_amount
incorrect_destination
unclear_proof
duplicate_proof
wrong_billing_month
other
```

## payment_proofs
Stores the transfer receipt attached to a payment, plus what an AI scan read out
of it. A proof is a child of a payment: `payment_id` is its only foreign key, and
owner/tenant/bill scoping is inherited by joining `payments` rather than
duplicated here.

Every extracted column is nullable because scanning is asynchronous — the row
exists with everything NULL until a worker picks it up.

```sql
CREATE TABLE payment_proofs (
  id UUID PRIMARY KEY,
  payment_id UUID NOT NULL REFERENCES payments(id) ON DELETE CASCADE,

  -- The object-store KEY, never a public URL. NOT NULL: the row is written in the
  -- same transaction as its payment, so a proofless proof cannot exist.
  proof_object_key VARCHAR(255) NOT NULL,
  submitter_notes TEXT,

  -- AI-extracted receipt fields. A successful scan must produce extracted_amount
  -- and extracted_transfer_date; the rest are best-effort, since real receipts
  -- often omit a sender bank or reference number. Enforced by the scanner, not by
  -- a column constraint, because a failed scan still needs its row.
  extracted_amount INTEGER,
  extracted_transfer_date TIMESTAMP,
  extracted_payment_method VARCHAR(50),
  extracted_sender_name VARCHAR(150),
  extracted_sender_bank VARCHAR(150),
  extracted_destination_account VARCHAR(150),
  extracted_reference_number VARCHAR(150),

  -- Verdict: the headline recommendation plus the checks behind it, so the review
  -- UI can explain itself. NULL means "could not be evaluated", which is distinct
  -- from false ("evaluated and failed").
  ai_recommendation VARCHAR(20)
    CHECK (ai_recommendation IS NULL OR ai_recommendation IN ('ok', 'not_ok')),
  ai_amount_matches BOOLEAN,
  ai_date_valid BOOLEAN,
  ai_destination_matches BOOLEAN,
  ai_notes TEXT,

  ai_status VARCHAR(20) NOT NULL DEFAULT 'pending'
    CHECK (ai_status IN ('pending', 'done', 'failed')),
  ai_scanned_at TIMESTAMP,
  ai_attempts SMALLINT NOT NULL DEFAULT 0,

  created_at TIMESTAMP NOT NULL,
  updated_at TIMESTAMP NOT NULL
);

-- One proof per payment: a re-submission replaces this row rather than adding one.
CREATE UNIQUE INDEX uq_payment_proof_per_payment ON payment_proofs (payment_id);

-- The scan worker's claim query; partial, so it covers only the queue.
CREATE INDEX idx_payment_proofs_scan_queue
  ON payment_proofs (created_at) WHERE ai_status = 'pending';
```

`ai_destination_matches` is always NULL today: there is no owner payout account
anywhere in this schema to compare a receipt's destination against, so the check
is reported as unevaluated rather than silently passed. Populating it requires an
owner-bank-account table first.

Note the naming fix relative to the retired `manual_payment_submissions` table:
the column is `proof_object_key`, and it holds an object key — the old `proof_url`
name described a URL it never contained.

## payment_gateway_transactions
Stores checkout/payment attempts created through the gateway.

```sql
CREATE TABLE payment_gateway_transactions (
  id UUID PRIMARY KEY,
  owner_id UUID NOT NULL REFERENCES owners(id),
  bill_id UUID NOT NULL REFERENCES bills(id),
  tenant_id UUID NOT NULL REFERENCES tenants(id),
  provider VARCHAR(50) NOT NULL,
  external_transaction_id VARCHAR(150),
  external_order_id VARCHAR(150) NOT NULL,
  checkout_url TEXT,
  amount INTEGER NOT NULL,
  currency VARCHAR(10) NOT NULL DEFAULT 'IDR',
  status VARCHAR(40) NOT NULL DEFAULT 'pending',
  expires_at TIMESTAMP,
  paid_at TIMESTAMP,
  raw_create_response JSONB,
  created_at TIMESTAMP NOT NULL,
  updated_at TIMESTAMP NOT NULL,
  UNIQUE(provider, external_order_id)
);

CREATE INDEX idx_pgt_owner_id ON payment_gateway_transactions(owner_id);
CREATE INDEX idx_pgt_bill_id ON payment_gateway_transactions(bill_id);
CREATE INDEX idx_pgt_status ON payment_gateway_transactions(status);
```

Allowed status:

```text
pending
paid
failed
expired
cancelled
```

## payment_gateway_webhook_events
Stores gateway webhook events for idempotency and audit.

```sql
CREATE TABLE payment_gateway_webhook_events (
  id UUID PRIMARY KEY,
  provider VARCHAR(50) NOT NULL,
  external_event_id VARCHAR(200),
  external_order_id VARCHAR(150),
  external_transaction_id VARCHAR(150),
  event_type VARCHAR(100),
  signature_valid BOOLEAN NOT NULL DEFAULT FALSE,
  processed BOOLEAN NOT NULL DEFAULT FALSE,
  processing_error TEXT,
  raw_payload JSONB NOT NULL,
  received_at TIMESTAMP NOT NULL,
  processed_at TIMESTAMP,
  UNIQUE(provider, external_event_id)
);

CREATE INDEX idx_pgwe_provider_order ON payment_gateway_webhook_events(provider, external_order_id);
CREATE INDEX idx_pgwe_processed ON payment_gateway_webhook_events(processed);
```

## Key Relationships

```text
owner has many rooms
owner has many tenants
room has many room_assignments
tenant has many room_assignments
room_assignment has many bills
bill has at most one active payment (pending_review or verified), plus any number of rejected ones
payment has at most one payment_proof
bill has many gateway transaction attempts
gateway transaction may create one payment
webhook events are stored for audit and idempotency
```
