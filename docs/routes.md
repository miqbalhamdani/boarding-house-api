# Route Index

Generated from `internal/server/router.go` and each handler's `Register` method.
Base prefix is `/api/v1` for everything except the health probes.

Auth column:
- **public** — no auth middleware
- **owner** — `middleware.RequireOwner` (owner_id derived from token)
- **tenant** — `middleware.RequireTenant` (tenant_id derived from token)

## Health / probes (unversioned)

| Method | Path | Auth | Handler |
|---|---|---|---|
| GET | `/healthz` | public | `HealthHandler.Live` |
| GET | `/readyz` | public | `HealthHandler.Ready` |

## Auth — `internal/handler/auth_handler.go`

| Method | Path | Auth | Handler |
|---|---|---|---|
| POST | `/api/v1/auth/owner/register` | public | `RegisterOwner` |
| POST | `/api/v1/auth/owner/login` | public | `LoginOwner` |
| POST | `/api/v1/auth/owner/refresh` | public | `RefreshOwner` |
| POST | `/api/v1/auth/tenant/login` | public | `LoginTenant` |
| POST | `/api/v1/auth/tenant/refresh` | public | `RefreshTenant` |
| GET | `/api/v1/owner/me` | owner | `OwnerMe` |
| GET | `/api/v1/tenant/me` | tenant | `TenantMe` |

## Users — `internal/handler/user_handler.go`

| Method | Path | Auth | Handler |
|---|---|---|---|
| POST | `/api/v1/users` | public | `Create` |
| GET | `/api/v1/users` | public | `List` |
| GET | `/api/v1/users/:id` | public | `GetByID` |

> These routes carry no auth middleware. Treat as scaffolding — confirm whether they should be removed or protected.

## Owner routes

### Rooms — `internal/handler/room_handler.go`

| Method | Path | Handler |
|---|---|---|
| GET | `/api/v1/owner/rooms` | `ListRooms` |
| POST | `/api/v1/owner/rooms` | `CreateRoom` |
| GET | `/api/v1/owner/rooms/:room_id` | `GetRoom` |
| PATCH | `/api/v1/owner/rooms/:room_id` | `UpdateRoom` |
| DELETE | `/api/v1/owner/rooms/:room_id` | `DeleteRoom` |

### Tenants — `internal/handler/tenant_handler.go`

| Method | Path | Handler |
|---|---|---|
| GET | `/api/v1/owner/tenants` | `ListTenants` |
| POST | `/api/v1/owner/tenants` | `CreateTenant` |
| GET | `/api/v1/owner/tenants/:tenant_id` | `GetTenant` |
| PATCH | `/api/v1/owner/tenants/:tenant_id` | `UpdateTenant` |
| DELETE | `/api/v1/owner/tenants/:tenant_id` | `DeleteTenant` |

### Onboarding — `internal/handler/onboarding_handler.go`

| Method | Path | Handler |
|---|---|---|
| POST | `/api/v1/owner/onboarding/assign-room` | `AssignRoom` |
| POST | `/api/v1/owner/onboarding/:room_assignment_id/cancel` | `Cancel` |

### Bills — `internal/handler/bill_handler.go`

| Method | Path | Handler |
|---|---|---|
| GET | `/api/v1/owner/bills` | `ListBills` |
| GET | `/api/v1/owner/bills/:bill_id` | `GetBill` |
| POST | `/api/v1/owner/bills/generate-monthly` | `GenerateMonthly` |
| POST | `/api/v1/owner/bills/mark-overdue` | `MarkOverdue` |

### Payments — `internal/handler/payment_handler.go`

| Method | Path | Handler |
|---|---|---|
| POST | `/api/v1/owner/bills/:bill_id/payments` | `Record` |
| GET | `/api/v1/owner/payments` | `ListPayments` |
| GET | `/api/v1/owner/payments/:payment_id` | `GetPayment` |
| POST | `/api/v1/owner/payments/:payment_id/verify` | `Verify` |
| POST | `/api/v1/owner/payments/:payment_id/reject` | `Reject` |

`GET /owner/payments` defaults to `?status=verified`; the review queue is the same
route with `?status=pending_review`.

### Dashboard — `internal/handler/dashboard_handler.go`

| Method | Path | Handler |
|---|---|---|
| GET | `/api/v1/owner/dashboard/summary` | `Summary` |

### Uploads — `internal/handler/upload_handler.go`

| Method | Path | Handler |
|---|---|---|
| POST | `/api/v1/owner/uploads/presign` | `PresignOwner` |

## Tenant routes

### Tenant portal — `internal/handler/tenant_portal_handler.go`

| Method | Path | Handler |
|---|---|---|
| GET | `/api/v1/tenant/my-room` | `MyRoom` |
| GET | `/api/v1/tenant/bills` | `ListBills` |
| GET | `/api/v1/tenant/bills/:bill_id` | `GetBill` |
| POST | `/api/v1/tenant/bills/:bill_id/pay` | `PayBill` |
| GET | `/api/v1/tenant/payments` | `ListPayments` |

### Payments — `internal/handler/payment_handler.go`

| Method | Path | Handler |
|---|---|---|
| POST | `/api/v1/tenant/bills/:bill_id/payment-proofs` | `SubmitProof` |
| GET | `/api/v1/tenant/bills/:bill_id/payment` | `GetTenantBillPayment` |

`PaymentHandler.Register` registers both the owner and the tenant groups: the two
entry points share one service and one code path, so they cannot drift.

### Uploads — `internal/handler/upload_handler.go`

| Method | Path | Handler |
|---|---|---|
| POST | `/api/v1/tenant/uploads/presign` | `PresignTenant` |
