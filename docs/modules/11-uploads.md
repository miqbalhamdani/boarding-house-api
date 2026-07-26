# Module 11: Presigned Uploads

## Goal
Let the owner and tenant frontends upload images directly to object storage
(MinIO/S3) without the backend ever proxying file bytes. The API only issues
short-lived presigned POST policies.

## Scope
Included:
- `POST /owner/uploads/presign` (owner token)
- `POST /tenant/uploads/presign` (tenant token)
- category allow-list with per-role access
- server-generated object keys
- presigned POST policy locked to exact key, exact content type, and max size

Excluded:
- file download/preview URLs (proof preview is handled by the payment
  verification module via `PresignGet`)
- upload progress tracking / resumable uploads
- non-image file types

## API Endpoints

### Create Presigned Upload URL

`POST /owner/uploads/presign` — owner token required
`POST /tenant/uploads/presign` — tenant token required

Request:
```json
{
  "category": "payment-proof",
  "content_type": "image/jpeg"
}
```

| Field | Type | Required | Notes |
| --- | --- | --- | --- |
| `category` | string | yes | One of the categories below, allowed for the caller's role |
| `content_type` | string | yes | `image/jpeg`, `image/png`, or `image/webp` |

Success response (`200 OK`):
```json
{
  "data": {
    "object_key": "payment-proofs/owners/{owner_id}/tenants/{tenant_id}/{uuid}.jpg",
    "upload_url": "https://s3.storage.example.com/second-house",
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
    "expires_at": "2026-07-25T10:15:00Z",
    "max_size_bytes": 5242880
  },
  "message": "Upload URL created"
}
```

| Field | Meaning |
| --- | --- |
| `object_key` | Server-generated key; pass this to follow-up APIs (e.g. proof submission) |
| `upload_url` | POST target on the object store |
| `fields` | Policy form fields; send all of them before the file |
| `expires_at` | UTC time the policy stops working |
| `max_size_bytes` | Max allowed file size (5 MB) |

Error responses:
- `400 VALIDATION_ERROR` — missing `category`/`content_type`, unknown category,
  category not allowed for the caller's role, or unsupported content type
- `401 UNAUTHORIZED` — missing/invalid token, or wrong token type for the route
- `500 INTERNAL_ERROR` — object store could not create the policy

## Categories

| Category | Allowed roles | Object key |
| --- | --- | --- |
| `payment-proof` | tenant | `payment-proofs/owners/{owner_id}/tenants/{tenant_id}/{uuid}.{ext}` |
| `room-photo` | owner | `room-photos/owners/{owner_id}/{uuid}.{ext}` |
| `image` | owner + tenant | `images/owners/{owner_id}/{uuid}.{ext}` (owner) / `images/owners/{owner_id}/tenants/{tenant_id}/{uuid}.{ext}` (tenant) |

## Upload Flow (Frontend)

1. `POST /{role}/uploads/presign` with `category` + `content_type`.
2. `POST {upload_url}` as `multipart/form-data`:
   - append every entry from `fields` first,
   - append the file as the final `file` field.
3. Object store validates key, content type, and 1..5 MB size from the signed
   policy and answers `204 No Content` on success.
4. Use `object_key` in the follow-up API call (e.g. submit payment proof).

## Business Rules
- Object keys are fully server-generated: token-derived owner/tenant prefix +
  UUID + extension. The client never chooses or influences the key.
- `owner_id` comes from the owner token; `tenant_id` and its parent `owner_id`
  come from the tenant token. Neither is accepted from the request body.
- The owner/tenant key prefix is the isolation guarantee: a tenant can only be
  issued (and later reference) keys under their own prefix.
- Content types are an allow-list (`image/jpeg`, `image/png`, `image/webp`);
  SVG, executables, and octet-stream are rejected.
- The presigned policy pins the exact key and exact content type and bounds the
  size to 1..5 MB — the object store enforces these, not just the API.
- Policy TTL is `STORAGE_UPLOAD_PRESIGN_TTL_MINUTES` (default 15 minutes).
- Presigned URLs are signed against the browser-facing endpoint
  (`STORAGE_PUBLIC_ENDPOINT`), not the internal Docker hostname.

## Acceptance Criteria
- Owner can presign `room-photo` and `image`; tenant gets 400 for `room-photo`.
- Tenant can presign `payment-proof` and `image`; owner gets 400 for
  `payment-proof`.
- Unknown category or unsupported content type returns 400 VALIDATION_ERROR.
- Uploading with the returned URL + fields succeeds within the TTL and fails
  after expiry.
- Object keys always carry the caller's token-derived owner/tenant prefix.
