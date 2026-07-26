package handler

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/iqbal-hamdani/go-backend/internal/model"
	"github.com/iqbal-hamdani/go-backend/internal/repository"
	"github.com/iqbal-hamdani/go-backend/internal/server/middleware"
	"github.com/iqbal-hamdani/go-backend/internal/service"
	"github.com/iqbal-hamdani/go-backend/internal/storage"
	"github.com/iqbal-hamdani/go-backend/pkg/auth"
	"github.com/iqbal-hamdani/go-backend/pkg/response"
)

// maxPaymentJSONBody bounds the payment/proof request bodies. Proof bytes never
// pass through the API — only an object key does — so the JSON payload is tiny;
// capping it keeps an authenticated caller from streaming an unbounded body into
// memory.
const maxPaymentJSONBody = 64 << 10 // 64KB

// PaymentHandler exposes the payment endpoints for both the owner workspace and
// the tenant portal. Owners record and review payments; tenants submit proof of a
// payment they made outside the application.
type PaymentHandler struct {
	svc service.PaymentService
	mgr *auth.Manager
}

// NewPaymentHandler constructs a PaymentHandler.
func NewPaymentHandler(svc service.PaymentService, mgr *auth.Manager) *PaymentHandler {
	return &PaymentHandler{svc: svc, mgr: mgr}
}

// Register attaches owner and tenant payment routes to the given router group.
func (h *PaymentHandler) Register(rg *gin.RouterGroup) {
	owner := rg.Group("/owner")
	owner.Use(middleware.RequireOwner(h.mgr))
	owner.POST("/bills/:bill_id/payments", h.Record)
	owner.GET("/payments", h.ListPayments)
	owner.GET("/payments/:payment_id", h.GetPayment)
	owner.POST("/payments/:payment_id/verify", h.Verify)
	owner.POST("/payments/:payment_id/reject", h.Reject)

	tenant := rg.Group("/tenant")
	tenant.Use(middleware.RequireTenant(h.mgr))
	tenant.POST("/bills/:bill_id/payment-proofs", h.SubmitProof)
	tenant.GET("/bills/:bill_id/payment", h.GetTenantBillPayment)
}

// Record records an owner-entered payment against a bill. The payment is verified
// on creation and the bill is marked paid in the same transaction.
func (h *PaymentHandler) Record(c *gin.Context) {
	ownerID := middleware.OwnerIDFromContext(c)
	reviewerID := middleware.OwnerUserIDFromContext(c)
	billID := c.Param("bill_id")

	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxPaymentJSONBody)

	var in model.RecordPaymentInput
	if err := c.ShouldBindJSON(&in); err != nil {
		response.Error(c, http.StatusBadRequest, response.CodeValidation, err.Error(), nil)
		return
	}

	payment, err := h.svc.Record(c.Request.Context(), ownerID, reviewerID, billID, in)
	respondPaymentWrite(c, payment, err, "Payment recorded")
}

// SubmitProof stores a tenant's proof of payment as a pending claim. Submitting
// again for the same bill replaces the proof on the existing claim.
func (h *PaymentHandler) SubmitProof(c *gin.Context) {
	tenantID := middleware.TenantIDFromContext(c)
	ownerID := middleware.TenantOwnerIDFromContext(c)
	billID := c.Param("bill_id")

	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxPaymentJSONBody)

	var in model.SubmitPaymentProofInput
	if err := c.ShouldBindJSON(&in); err != nil {
		response.Error(c, http.StatusBadRequest, response.CodeValidation, "proof_object_key is required", nil)
		return
	}

	payment, err := h.svc.SubmitProof(c.Request.Context(), tenantID, ownerID, billID, in)
	respondPaymentWrite(c, payment, err, "Payment proof submitted for review")
}

// respondPaymentWrite maps the outcomes shared by the owner-record and
// tenant-submit paths, so the two entry points can never drift in status codes.
func respondPaymentWrite(c *gin.Context, payment *model.Payment, err error, successMsg string) {
	switch {
	case errors.Is(err, repository.ErrNotFound):
		response.Error(c, http.StatusNotFound, response.CodeNotFound, "bill not found", nil)
	case errors.Is(err, service.ErrBillAlreadyPaid),
		errors.Is(err, service.ErrBillNotPayable),
		errors.Is(err, service.ErrPaymentUnderReview),
		errors.Is(err, service.ErrDuplicatePayment):
		response.Error(c, http.StatusConflict, response.CodeConflict, err.Error(), nil)
	case errors.Is(err, service.ErrPaymentAmountMismatch),
		errors.Is(err, service.ErrInvalidPaymentMethod),
		errors.Is(err, service.ErrInvalidPaymentDate),
		errors.Is(err, service.ErrInvalidProofObjectKey),
		errors.Is(err, service.ErrProofObjectNotFound),
		errors.Is(err, storage.ErrUnsupportedContentType),
		errors.Is(err, storage.ErrFileTooLarge),
		errors.Is(err, storage.ErrEmptyFile):
		response.Error(c, http.StatusBadRequest, response.CodeValidation, err.Error(), nil)
	case err != nil:
		response.Error(c, http.StatusInternalServerError, response.CodeInternal, "could not record payment", nil)
	default:
		response.Success(c, http.StatusCreated, payment, successMsg)
	}
}

// ListPayments lists owner payments. Without ?status the list contains verified
// payments only; the review queue asks for ?status=pending_review.
func (h *PaymentHandler) ListPayments(c *gin.Context) {
	ownerID := middleware.OwnerIDFromContext(c)

	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "20"))

	filter := model.ListPaymentsFilter{
		Status:   c.Query("status"),
		TenantID: c.Query("tenant_id"),
		Month:    c.Query("month"),
		Page:     page,
		Limit:    limit,
	}

	result, err := h.svc.List(c.Request.Context(), ownerID, filter)
	if err != nil {
		response.Error(c, http.StatusInternalServerError, response.CodeInternal, "could not list payments", nil)
		return
	}
	response.Success(c, http.StatusOK, result, "Success")
}

// GetPayment returns one payment of any status, including its proof and a
// short-lived presigned proof view URL.
func (h *PaymentHandler) GetPayment(c *gin.Context) {
	ownerID := middleware.OwnerIDFromContext(c)
	paymentID := c.Param("payment_id")

	payment, err := h.svc.GetByID(c.Request.Context(), paymentID, ownerID)
	if errors.Is(err, repository.ErrNotFound) {
		response.Error(c, http.StatusNotFound, response.CodeNotFound, "payment not found", nil)
		return
	}
	if err != nil {
		response.Error(c, http.StatusInternalServerError, response.CodeInternal, "could not fetch payment", nil)
		return
	}
	response.Success(c, http.StatusOK, payment, "Success")
}

// GetTenantBillPayment returns the latest payment for one of the tenant's own
// bills, whatever its status, so the portal can show a claim under review.
func (h *PaymentHandler) GetTenantBillPayment(c *gin.Context) {
	tenantID := middleware.TenantIDFromContext(c)
	ownerID := middleware.TenantOwnerIDFromContext(c)
	billID := c.Param("bill_id")

	payment, err := h.svc.GetForTenantBill(c.Request.Context(), tenantID, ownerID, billID)
	if errors.Is(err, repository.ErrNotFound) {
		response.Error(c, http.StatusNotFound, response.CodeNotFound, "no payment found for this bill", nil)
		return
	}
	if err != nil {
		response.Error(c, http.StatusInternalServerError, response.CodeInternal, "could not fetch payment", nil)
		return
	}
	response.Success(c, http.StatusOK, payment, "Success")
}

// Verify accepts a pending payment: the bill becomes paid and, for a first
// payment, the tenancy activates.
func (h *PaymentHandler) Verify(c *gin.Context) {
	ownerID := middleware.OwnerIDFromContext(c)
	reviewerID := middleware.OwnerUserIDFromContext(c)
	paymentID := c.Param("payment_id")

	var in model.VerifyPaymentInput
	if err := c.ShouldBindJSON(&in); err != nil {
		response.Error(c, http.StatusBadRequest, response.CodeValidation, err.Error(), nil)
		return
	}

	payment, err := h.svc.Verify(c.Request.Context(), ownerID, paymentID, reviewerID, in)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		response.Error(c, http.StatusNotFound, response.CodeNotFound, "payment not found", nil)
	case errors.Is(err, service.ErrPaymentNotPending),
		errors.Is(err, service.ErrBillAlreadyPaid),
		errors.Is(err, service.ErrBillNotPayable):
		response.Error(c, http.StatusConflict, response.CodeConflict, err.Error(), nil)
	case errors.Is(err, service.ErrPaymentAmountMismatch):
		response.Error(c, http.StatusBadRequest, response.CodeValidation, err.Error(), nil)
	case err != nil:
		response.Error(c, http.StatusInternalServerError, response.CodeInternal, "could not verify payment", nil)
	default:
		response.Success(c, http.StatusOK, payment, "Payment verified")
	}
}

// Reject declines a pending payment with a required reason. The bill is untouched
// and the tenant is free to submit a corrected proof.
func (h *PaymentHandler) Reject(c *gin.Context) {
	ownerID := middleware.OwnerIDFromContext(c)
	reviewerID := middleware.OwnerUserIDFromContext(c)
	paymentID := c.Param("payment_id")

	var in model.RejectPaymentInput
	if err := c.ShouldBindJSON(&in); err != nil {
		response.Error(c, http.StatusBadRequest, response.CodeValidation, err.Error(), nil)
		return
	}

	err := h.svc.Reject(c.Request.Context(), ownerID, paymentID, reviewerID, in)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		response.Error(c, http.StatusNotFound, response.CodeNotFound, "payment not found", nil)
	case errors.Is(err, service.ErrRejectReasonRequired):
		response.Error(c, http.StatusBadRequest, response.CodeValidation, err.Error(), nil)
	case errors.Is(err, service.ErrPaymentNotPending):
		response.Error(c, http.StatusConflict, response.CodeConflict, err.Error(), nil)
	case err != nil:
		response.Error(c, http.StatusInternalServerError, response.CodeInternal, "could not reject payment", nil)
	default:
		response.Success(c, http.StatusOK, nil, "Payment rejected")
	}
}
